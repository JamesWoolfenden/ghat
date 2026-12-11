package core

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/rs/zerolog/log"
	"gopkg.in/yaml.v3"
)

// pinnedImageRe matches an already-pinned image digest comment: @sha256:hex # tag
var (
	pinnedImageRe  = regexp.MustCompile(`@(sha256:[0-9a-f]+)\s+#\s+(\S+)`)
	gitlabCIFileRe = regexp.MustCompile(`\.gitlab-ci\.ya?ml$`)
)

// replaceWithComment replaces oldStr (and any trailing " # ..." comment on the
// same line) with newStr. This prevents duplicate comments accumulating when
// ghat re-processes already-pinned references it wrote with trailing tag comments.
func replaceWithComment(s, oldStr, newStr string) string {
	if !strings.Contains(s, oldStr) {
		return s
	}
	re := regexp.MustCompile(regexp.QuoteMeta(oldStr) + `(?:\s+#[^\n]*)?`)
	return re.ReplaceAllLiteralString(s, newStr)
}

// hasBareDigestNoTag reports whether image is pinned to a digest with no tag at
// all (e.g. "gcr.io/distroless/static@sha256:..."), as opposed to a tag+digest
// or tag-only reference. Used to decide whether a "# tag" readability comment
// should be attached when confirming an already-pinned reference.
func hasBareDigestNoTag(image string) bool {
	beforeDigest, _, found := strings.Cut(image, "@sha256:")
	if !found {
		return false
	}
	repoPart := beforeDigest
	if slash := strings.LastIndex(beforeDigest, "/"); slash != -1 {
		repoPart = beforeDigest[slash+1:]
	}
	return !strings.Contains(repoPart, ":")
}

const gitlab = ".gitlab-ci.yml"

type gitlabProjectError struct {
	directory string
}

func (e *gitlabProjectError) Error() string {
	return fmt.Sprintf("gitlab project not found in directory: %s", e.directory)
}

type gitlabProjectEmptyError struct {
	file string
}

func (e *gitlabProjectEmptyError) Error() string {
	return fmt.Sprintf("gitlab project empty: %s", e.file)
}

// ImageReference represents a container image reference
type ImageReference struct {
	Registry    string
	Repository  string
	Tag         string
	Digest      string
	Original    string
	TagImplicit bool // true when no tag was written in the source (defaulted to latest)

	// Fixed means the tag must not change: it came from a variable, so the text
	// written back would no longer match the image that was resolved.
	Fixed bool
	// CommentTag is the tag a "# tag" comment gives an image pinned as
	// repo@sha256:... with no tag in its text. Callers set it so getImageDigest
	// can tell whether a newer release exists; it never changes the pinned digest
	// when none does.
	CommentTag string
	// UpgradedFrom is the tag written in the source when getImageDigest moved the
	// reference to a newer one, so callers can rewrite the tag in place.
	UpgradedFrom string
}

func (f *Flags) UpdateGitlab() error {
	if f.Directory == "" {
		return &directoryReadError{directory: f.Directory}
	}

	projectFile := path.Join(f.Directory, gitlab)

	project, err := os.ReadFile(projectFile)
	if err != nil {
		if os.IsNotExist(err) {
			log.Info().Msgf("no %s found in %s, skipping", gitlab, f.Directory)
			return nil
		}
		return &gitlabProjectError{directory: f.Directory}
	}

	if len(project) == 0 {
		return &gitlabProjectEmptyError{file: projectFile}
	}

	warnRunInstalls(projectFile, project)

	fileInfo, err := os.Stat(projectFile)
	if err != nil {
		return &gitlabProjectError{directory: f.Directory}
	}

	if fileInfo.Size() == 0 {
		return &gitlabProjectEmptyError{file: projectFile}
	}

	// Parse YAML to find all images
	images, err := extractImages(string(project))
	if err != nil {
		log.Warn().Err(err).Msg("Failed to extract images from YAML")
		return err
	}

	if len(images) == 0 {
		log.Info().Msg("No container images found in GitLab CI configuration")
		return nil
	}

	// Snapshot existing digest→tag mappings before YAML strips comments.
	pinnedImages := parsePinnedImages(string(project))

	// Process each image
	replacement := string(project)
	for _, imageStr := range images {
		imageStr = strings.TrimSpace(imageStr)
		if imageStr == "" {
			continue
		}

		if ok, reason := imageLineSuppression(string(project), imageStr); ok {
			log.Info().Str("image", imageStr).Str("reason", reason).Msg("skipping suppressed image")
			continue
		}

		// Parse the image reference
		imgRef := parseImageReference(imageStr)
		bareDigest := hasBareDigestNoTag(imageStr)
		if bareDigest {
			imgRef.CommentTag = commentTagFor(string(project), imageStr)
		}
		log.Info().Str("image", imageStr).Msg("Processing image")

		// Get the digest for the image
		digest, err := f.getImageDigest(&imgRef)
		if err != nil {
			log.Warn().Err(err).Str("image", imageStr).Msg("Failed to get digest, skipping")
			continue
		}

		// Detect tag mutation: same tag, different digest.
		if cur, ok := pinnedImages[imgRef.Tag]; ok && isTagMutation(cur, imgRef.Tag, digest, imgRef.Tag) {
			log.Warn().Msgf("SUSPICIOUS: %s — digest changed from %s to %s with the same tag. "+
				"The image tag may have been repointed to a different layer. Verify before accepting.", imageStr, cur, digest)
		}

		// Create new image reference with digest
		newImageRef := formatImageWithDigest(imgRef, digest)
		log.Info().
			Str("old", imageStr).
			Str("new", newImageRef).
			Msg("Image update")

		replacement = rewritePinnedImage(replacement, imageStr, imgRef, digest, bareDigest)
	}

	f.printDiff(projectFile, string(project), replacement)

	// Write file if not dry-run
	if !f.DryRun && string(project) != replacement {
		err = safeWriteFile(projectFile, []byte(replacement), 0644)
		if err != nil {
			return fmt.Errorf("failed to write GitLab CI file: %w", err)
		}
		log.Info().Msg("GitLab CI file updated successfully")
	}

	return nil
}

// extractImages finds all container image references in GitLab CI YAML
func extractImages(content string) ([]string, error) {
	var images []string
	var data interface{}

	err := yaml.Unmarshal([]byte(content), &data)
	if err != nil {
		return nil, fmt.Errorf("failed to parse YAML: %w", err)
	}

	// Recursively search for image fields
	findImages(data, &images)

	// Map iteration order is randomized; sort so callers/tests get a stable result.
	sort.Strings(images)

	return images, nil
}

// findImages recursively searches for image fields in YAML structure
func findImages(data interface{}, images *[]string) {
	switch v := data.(type) {
	case map[string]interface{}:
		for key, value := range v {
			if key == "image" {
				// Handle both string and object formats
				switch img := value.(type) {
				case string:
					// Simple format: image: "nginx:latest"
					if img != "" && !strings.HasPrefix(img, "$") {
						*images = append(*images, img)
					}
				case map[string]interface{}:
					// Object format: image: { name: "nginx:latest" }
					if named, ok := img["name"].(string); ok && named != "" && !strings.HasPrefix(named, "$") {
						*images = append(*images, named)
					}
				}
			} else {
				// Recurse into nested structures
				findImages(value, images)
			}
		}
	case []interface{}:
		for _, item := range v {
			findImages(item, images)
		}
	}
}

// parseImageReference parses a container image reference into components
func parseImageReference(image string) ImageReference {
	ref := ImageReference{
		Original: image,
	}

	// Check if already has digest
	if strings.Contains(image, "@sha256:") {
		parts := strings.Split(image, "@")
		ref.Digest = parts[1]
		image = parts[0]
	}

	// Split registry/repository and tag
	var repoTag string
	if strings.Contains(image, "/") {
		// Has registry
		firstSlash := strings.Index(image, "/")
		potentialRegistry := image[:firstSlash]

		// Check if it's actually a registry (contains . or : or is localhost)
		if strings.Contains(potentialRegistry, ".") ||
			strings.Contains(potentialRegistry, ":") ||
			potentialRegistry == "localhost" {
			ref.Registry = potentialRegistry
			repoTag = image[firstSlash+1:]
		} else {
			// No registry, default to Docker Hub
			ref.Registry = "docker.io"
			repoTag = image
		}
	} else {
		// No registry, default to Docker Hub
		ref.Registry = "docker.io"
		repoTag = image
	}

	// Split repository and tag
	if strings.Contains(repoTag, ":") {
		parts := strings.Split(repoTag, ":")
		ref.Repository = parts[0]
		ref.Tag = parts[1]
	} else {
		ref.Repository = repoTag
		if ref.Digest == "" {
			// No tag and no digest — a genuinely untagged reference (e.g. "FROM alpine").
			// Default to "latest" so callers can resolve a concrete tag.
			ref.Tag = "latest"
			ref.TagImplicit = true
		}
		// else: already pinned by digest with no tag at all (e.g. "image@sha256:...").
		// Leave Tag empty rather than inventing "latest" — there is no tag in the
		// source to resolve a fresh digest against or compare for mutation.
	}

	// Docker Hub short names need library/ prefix
	if ref.Registry == "docker.io" && !strings.Contains(ref.Repository, "/") {
		ref.Repository = "library/" + ref.Repository
	}

	return ref
}

// bestSemanticTag queries the registry for all tags on an image and returns
// the highest stable semver tag. Falls back to "latest" if none are found.
// Only used when the source image had no explicit tag (e.g. FROM alpine).
func (f *Flags) bestSemanticTag(ref ImageReference) string {
	repoStr := ref.Registry + "/" + ref.Repository
	repo, err := name.NewRepository(repoStr)
	if err != nil {
		return "latest"
	}

	opts := []remote.Option{remote.WithAuthFromKeychain(authn.DefaultKeychain)}
	tags, err := remote.List(repo, opts...)
	if err != nil {
		return "latest"
	}

	// Convert to []interface{} so pickLatestTag can be reused.
	items := make([]interface{}, 0, len(tags))
	for _, t := range tags {
		items = append(items, map[string]interface{}{"name": t})
	}
	if len(items) == 0 {
		return "latest"
	}

	if f.Days != nil && *f.Days > 0 {
		return pickTagBefore(ref, tags, *f.Days)
	}

	best := tags[pickLatestTag(items)]
	if best == "" {
		return "latest"
	}
	return best
}

// getImageDigest retrieves the SHA256 digest for a container image.
//
// go-containerregistry's default keychain reads ~/.docker/config.json plus any
// configured credential helpers, which transparently covers Docker Hub's
// anonymous-token dance, GCR/AR, ECR, and any registry the user has run
// `docker login` against (notably internal Artifactory). It also sends the
// full Accept header set (manifest list / OCI index), so multi-arch images
// resolve to the index digest rather than a single-arch manifest.
func (f *Flags) getImageDigest(ref *ImageReference) (string, error) {
	if ref.TagImplicit {
		ref.Tag = f.bestSemanticTag(*ref)
		if ref.Tag == "" {
			return "", fmt.Errorf("no tag of %s is old enough for the --stable cooldown", ref.Repository)
		}
		log.Info().Str("image", ref.Repository).Str("tag", ref.Tag).Msg("resolved implicit tag to best semantic version")
	}

	// An explicit tag moves to the newest release in its stream, like an Action
	// does, unless --pin-only; --stable applies to the move. A digest-only pin
	// (repo@sha256:... # tag) has its tag in the comment: that tag says which
	// stream to follow, but the pin itself stays put unless a newer release exists.
	current := ref.Tag
	if current == "" && ref.Digest != "" {
		current = ref.CommentTag
	}
	if current != "" {
		probe := *ref
		probe.Tag = current
		if next := f.upgradeImageTag(probe); next != current {
			log.Info().Str("image", ref.Repository).Str("from", current).Str("to", next).Msg("upgrading image tag")
			ref.UpgradedFrom, ref.Tag = current, next
		}
	}

	var imageStr string
	bareDigestPin := ref.Tag == "" && ref.Digest != ""
	if bareDigestPin {
		// Already pinned by digest with no tag — resolve by digest directly rather
		// than falling back to an implicit "latest" tag that may point elsewhere.
		imageStr = ref.Registry + "/" + ref.Repository + "@" + ref.Digest
		if ref.Registry == "docker.io" {
			imageStr = strings.TrimPrefix(ref.Repository, "library/") + "@" + ref.Digest
		}
	} else {
		imageStr = ref.Registry + "/" + ref.Repository + ":" + ref.Tag
		if ref.Registry == "docker.io" {
			imageStr = strings.TrimPrefix(ref.Repository, "library/") + ":" + ref.Tag
		}
	}

	const digestKeyPrefix = "digest:"
	cacheKey := digestKeyPrefix + imageStr
	if f.Cache != nil {
		if cached, ok := f.Cache.Get(cacheKey); ok {
			if s, ok := cached.(string); ok {
				return s, nil
			}
		}
	}

	parsed, err := name.ParseReference(imageStr)
	if err != nil {
		return "", fmt.Errorf("parse %q: %w", imageStr, err)
	}

	desc, err := remote.Head(parsed, remote.WithAuthFromKeychain(authn.DefaultKeychain))
	// The --github-token fallback for ghcr.io (private images, no local docker login) is
	// only tried after the keychain/anonymous lookup fails, never instead of it: a token
	// without read:packages - e.g. `gh auth token`'s OAuth token - makes ghcr answer 403
	// even for public images rather than falling back to anonymous access.
	if err != nil && f.GitHubToken != "" && parsed.Context().RegistryStr() == "ghcr.io" {
		desc, err = remote.Head(parsed, remote.WithAuth(&authn.Bearer{Token: f.GitHubToken}))
	}
	if err != nil {
		return "", fmt.Errorf("resolve digest for %q: %w", ref.Original, err)
	}

	digest := desc.Digest.String()
	if f.Cache != nil {
		_ = f.Cache.Set(cacheKey, digest)
	}

	if bareDigestPin {
		// The digest itself is already fixed above by @digest lookup — this only
		// attaches a human-readable "# tag" annotation for callers that write one,
		// without changing which artifact is pinned. Only annotate when the best
		// tag actually coerces to a semantic version: images like
		// gcr.io/distroless/static tag by git commit SHA, not semver, and
		// bestSemanticTag falls back to the registry's first listed tag in that
		// case — annotating with that would be misleading, so leave it blank.
		if candidate := f.bestSemanticTag(*ref); coerceSemver(candidate) != "" {
			ref.Tag = candidate
		}
	}

	return digest, nil
}

// retagPrefix returns the text of an already-digest-pinned image up to its
// "@sha256:", with the tag swapped when getImageDigest upgraded it. Without
// this the caller would write the old tag beside the new tag's digest.
func retagPrefix(prefix string, ref ImageReference) string {
	if ref.UpgradedFrom == "" {
		return prefix
	}
	if base, ok := strings.CutSuffix(prefix, ":"+ref.UpgradedFrom); ok {
		return base + ":" + ref.Tag
	}
	return prefix
}

// formatImageWithDigest creates the new image reference with digest
func formatImageWithDigest(ref ImageReference, digest string) string {
	var result strings.Builder

	// Don't include docker.io prefix for Docker Hub images in output (keep them simple)
	if ref.Registry == "docker.io" {
		// Remove library/ prefix for official images
		repo := ref.Repository

		repo = strings.TrimPrefix(repo, "library/")

		result.WriteString(repo)
	} else {
		result.WriteString(ref.Registry)
		result.WriteString("/")
		result.WriteString(ref.Repository)
	}

	result.WriteString("@")
	result.WriteString(digest)
	result.WriteString(" # ")
	result.WriteString(ref.Tag)

	return result.String()
}

// parsePinnedImages scans raw file content for already-pinned image references
// in the form "@sha256:hex # tag" and returns a map of tag → digest.
// This must be called before YAML parsing since YAML strips comments.
func parsePinnedImages(content string) map[string]string {
	pinned := make(map[string]string)
	for _, m := range pinnedImageRe.FindAllStringSubmatch(content, -1) {
		digest, tag := m[1], m[2]
		pinned[tag] = digest
	}
	return pinned
}

// GetGitlabFiles finds GitLab CI files in the entries
func (f *Flags) GetGitlabFiles() []string {
	var gitlabFiles []string

	// Check if there's a .gitlab-ci.yml in the directory
	gitlabFile := path.Join(f.Directory, gitlab)
	if _, err := os.Stat(gitlabFile); err == nil {
		gitlabFiles = append(gitlabFiles, gitlabFile)
		return gitlabFiles
	}

	// Also check in entries
	for _, entry := range f.Entries {
		if gitlabCIFileRe.MatchString(entry) {
			gitlabFiles = append(gitlabFiles, entry)
		}
	}

	return gitlabFiles
}

// gitlabComponentPath parses a component name like
// "gitlab.com/components/opentofu/full-pipeline" into its host and project path
// ("gitlab.com", "components/opentofu"). The last path segment is the component
// name within the project and is not returned here.
func gitlabComponentPath(name string) (host, projectPath string, err error) {
	slash := strings.Index(name, "/")
	if slash < 0 {
		return "", "", fmt.Errorf("invalid component path %q: missing host", name)
	}
	host = name[:slash]
	rest := name[slash+1:]
	last := strings.LastIndex(rest, "/")
	if last < 0 {
		return "", "", fmt.Errorf("component path %q must have at least namespace/project/component", name)
	}
	return host, rest[:last], nil
}

// gitlabGet performs an authenticated GET against the GitLab API and returns the
// decoded JSON body. The caller owns the response.
func gitlabGet(apiURL, token string, out interface{}) error {
	client := &http.Client{Timeout: 30 * time.Second}
	req, err := http.NewRequest("GET", apiURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "ghat")
	if token != "" {
		req.Header.Set("PRIVATE-TOKEN", token)
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("GitLab API request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("GitLab API %s returned %s: %s", apiURL, resp.Status, string(body))
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// ResolveGitLabComponentSHA resolves a GitLab CI component reference tag to its
// underlying commit SHA via the GitLab project tags API.
// name is the component path like "gitlab.com/components/opentofu/full-pipeline"
// and version is the tag like "0.1.0".
func ResolveGitLabComponentSHA(name, version, token string) (string, error) {
	host, projectPath, err := gitlabComponentPath(name)
	if err != nil {
		return "", err
	}
	encodedProject := strings.ReplaceAll(url.QueryEscape(projectPath), "+", "%20")
	apiURL := fmt.Sprintf("https://%s/api/v4/projects/%s/repository/tags/%s",
		host, encodedProject, url.QueryEscape(version))

	var tagResp struct {
		Commit struct {
			ID string `json:"id"`
		} `json:"commit"`
	}
	if err := gitlabGet(apiURL, token, &tagResp); err != nil {
		return "", err
	}
	if tagResp.Commit.ID == "" {
		return "", fmt.Errorf("no commit SHA in GitLab tag response for %s@%s", name, version)
	}
	return tagResp.Commit.ID, nil
}

// ResolveGitLabComponentLatest resolves the latest release tag of a GitLab CI
// component project and returns its commit SHA and tag name. It queries the
// releases API first (which respects release ordering), then falls back to the
// repository tags API.
func ResolveGitLabComponentLatest(name, token string) (sha, tag string, err error) {
	host, projectPath, err := gitlabComponentPath(name)
	if err != nil {
		return "", "", err
	}
	encodedProject := strings.ReplaceAll(url.QueryEscape(projectPath), "+", "%20")

	// Try the releases API first — returns newest release first.
	releasesURL := fmt.Sprintf("https://%s/api/v4/projects/%s/releases?per_page=1", host, encodedProject)
	var releases []struct {
		TagName string `json:"tag_name"`
		Commit  struct {
			ID string `json:"id"`
		} `json:"commit"`
	}
	if e := gitlabGet(releasesURL, token, &releases); e == nil && len(releases) > 0 && releases[0].Commit.ID != "" {
		return releases[0].Commit.ID, releases[0].TagName, nil
	}

	// Fall back to tags API.
	tagsURL := fmt.Sprintf("https://%s/api/v4/projects/%s/repository/tags?per_page=1", host, encodedProject)
	var tags []struct {
		Name   string `json:"name"`
		Commit struct {
			ID string `json:"id"`
		} `json:"commit"`
	}
	if err := gitlabGet(tagsURL, token, &tags); err != nil {
		return "", "", err
	}
	if len(tags) == 0 || tags[0].Commit.ID == "" {
		return "", "", fmt.Errorf("no tags found for component %s", name)
	}
	return tags[0].Commit.ID, tags[0].Name, nil
}
