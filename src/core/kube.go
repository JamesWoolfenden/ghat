package core

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/rs/zerolog/log"
	"gopkg.in/yaml.v3"
)

var k8sKinds = map[string]bool{
	"Pod":         true,
	"Deployment":  true,
	"StatefulSet": true,
	"DaemonSet":   true,
	"Job":         true,
	"CronJob":     true,
	"ReplicaSet":  true,
}

// UpdateKubes pins all Kubernetes manifests and Docker Compose files found in the scanned entries.
func (f *Flags) UpdateKubes() error {
	for _, file := range f.GetKubeFiles() {
		if err := f.UpdateKube(file); err != nil {
			if f.ContinueOnError {
				log.Warn().Err(err).Str("file", file).Msg("skipping file")
				continue
			}
			return err
		}
	}
	for _, file := range f.GetComposeFiles() {
		if err := f.UpdateCompose(file); err != nil {
			if f.ContinueOnError {
				log.Warn().Err(err).Str("file", file).Msg("skipping file")
				continue
			}
			return err
		}
	}
	return nil
}

// UpdateKube pins container image references in a single Kubernetes manifest file.
func (f *Flags) UpdateKube(file string) error {
	content, err := os.ReadFile(file)
	if err != nil {
		return fmt.Errorf("failed to read %s: %w", file, err)
	}

	images, err := extractKubeImages(string(content))
	if err != nil {
		return fmt.Errorf("failed to extract images from %s: %w", file, err)
	}

	// Snapshot existing digest→tag mappings before YAML strips comments.
	pinnedImages := parsePinnedImages(string(content))

	replacement := string(content)
	for _, imageStr := range images {
		if ok, reason := imageLineSuppression(string(content), imageStr); ok {
			log.Info().Str("image", imageStr).Str("reason", reason).Msg("skipping suppressed image")
			continue
		}
		imgRef := parseImageReference(imageStr)
		bareDigest := hasBareDigestNoTag(imageStr)
		digest, err := f.getImageDigest(&imgRef)
		if err != nil {
			log.Warn().Err(err).Str("image", imageStr).Msg("failed to get digest, skipping")
			continue
		}

		// Detect tag mutation: same tag, different digest.
		if cur, ok := pinnedImages[imgRef.Tag]; ok && isTagMutation(cur, imgRef.Tag, digest, imgRef.Tag) {
			log.Warn().Msgf("SUSPICIOUS: %s — digest changed from %s to %s with the same tag. "+
				"The image tag may have been repointed to a different layer. Verify before accepting.", imageStr, cur, digest)
		}

		// For already-SHA-pinned images: replace only the digest, preserving
		// any existing # tag comment. For fresh images: write full # tag annotation.
		if at := strings.Index(imageStr, "@sha256:"); at >= 0 {
			newRef := retagPrefix(imageStr[:at], imgRef) + "@" + digest
			if bareDigest && imgRef.Tag != "" {
				// Already fully pinned by digest — the digest itself is unchanged
				// above; this only attaches a "# tag" readability annotation.
				newRef += " # " + imgRef.Tag
			}
			replacement = strings.ReplaceAll(replacement, imageStr, newRef)
		} else {
			replacement = replaceWithComment(replacement, imageStr, formatImageWithDigest(imgRef, digest))
		}
	}

	f.printDiff(file, string(content), replacement)

	if !f.DryRun && string(content) != replacement {
		if err := safeWriteFile(file, []byte(replacement), 0644); err != nil {
			return fmt.Errorf("failed to write %s: %w", file, err)
		}
	}

	return nil
}

// GetKubeFiles returns all Kubernetes manifest files from the scanned entries.
func (f *Flags) GetKubeFiles() []string {
	var files []string
	for _, entry := range f.Entries {
		if isKubeManifest(entry) {
			files = append(files, entry)
		}
	}
	return files
}

// isKubeManifest returns true if the file is a YAML file containing at least one
// recognised Kubernetes resource kind.
func isKubeManifest(file string) bool {
	if !strings.HasSuffix(file, ".yml") && !strings.HasSuffix(file, ".yaml") {
		return false
	}
	content, err := os.ReadFile(file)
	if err != nil {
		return false
	}
	return hasKubeResource(string(content))
}

// HasKubeResource reports whether content contains at least one recognised
// Kubernetes resource (apiVersion + known workload kind).
func HasKubeResource(content []byte) bool { return hasKubeResource(string(content)) }

// hasKubeResource reports whether the content contains at least one K8s resource.
func hasKubeResource(content string) bool {
	dec := yaml.NewDecoder(strings.NewReader(content))
	for {
		var doc map[string]interface{}
		if err := dec.Decode(&doc); err != nil {
			break
		}
		kind, _ := doc["kind"].(string)
		if _, hasAPI := doc["apiVersion"]; hasAPI && k8sKinds[kind] {
			return true
		}
	}
	return false
}

// extractKubeImages returns all container image strings found in a Kubernetes
// manifest. The file may contain multiple documents separated by ---.
func extractKubeImages(content string) ([]string, error) {
	var images []string
	dec := yaml.NewDecoder(strings.NewReader(content))
	for {
		var doc interface{}
		if err := dec.Decode(&doc); err != nil {
			if err == io.EOF {
				break
			}
			return nil, fmt.Errorf("failed to parse YAML: %w", err)
		}
		findKubeImages(doc, &images)
	}
	sort.Strings(images)
	return images, nil
}

// findKubeImages recursively walks the YAML tree and collects image strings from
// containers and initContainers specs.
func findKubeImages(data interface{}, images *[]string) {
	switch v := data.(type) {
	case map[string]interface{}:
		for key, value := range v {
			if key == "containers" || key == "initContainers" {
				if list, ok := value.([]interface{}); ok {
					for _, item := range list {
						if c, ok := item.(map[string]interface{}); ok {
							if img, ok := c["image"].(string); ok && img != "" && !isKubeVarRef(img) {
								// Strip any trailing # comment (occurs when YAML value is quoted
								// and ghat previously wrote "image@sha256:digest # tag" inside quotes).
								if idx := strings.Index(img, " # "); idx >= 0 {
									img = img[:idx]
								}
								*images = append(*images, img)
							}
						}
					}
				}
			} else {
				findKubeImages(value, images)
			}
		}
	case []interface{}:
		for _, item := range v {
			findKubeImages(item, images)
		}
	}
}

// isKubeVarRef returns true for Kubernetes variable substitution references
// like $(VAR_NAME) that should not be pinned.
func isKubeVarRef(s string) bool {
	return strings.HasPrefix(s, "$")
}

// composeFileNames is the set of canonical Docker Compose file names.
var composeFileNames = map[string]bool{
	"docker-compose.yml":  true,
	"docker-compose.yaml": true,
	"compose.yml":         true,
	"compose.yaml":        true,
}

// GetComposeFiles returns all Docker Compose files from the scanned entries.
func (f *Flags) GetComposeFiles() []string {
	var files []string
	for _, entry := range f.Entries {
		if isComposeFile(entry) {
			files = append(files, entry)
		}
	}
	return files
}

// isComposeFile returns true for files with a canonical Docker Compose filename.
func isComposeFile(file string) bool {
	return composeFileNames[strings.ToLower(filepath.Base(file))]
}

// UpdateCompose pins image references in a Docker Compose file to SHA digests.
func (f *Flags) UpdateCompose(file string) error {
	content, err := os.ReadFile(file)
	if err != nil {
		return fmt.Errorf("failed to read %s: %w", file, err)
	}

	// extractImages (from gitlab.go) does a generic recursive walk for image: keys.
	images, err := extractImages(string(content))
	if err != nil {
		return fmt.Errorf("failed to extract images from %s: %w", file, err)
	}

	pinnedImages := parsePinnedImages(string(content))
	replacement := string(content)
	for _, imageStr := range images {
		imgRef := parseImageReference(imageStr)
		bareDigest := hasBareDigestNoTag(imageStr)
		digest, err := f.getImageDigest(&imgRef)
		if err != nil {
			log.Warn().Err(err).Str("image", imageStr).Msg("failed to get digest, skipping")
			continue
		}
		if cur, ok := pinnedImages[imgRef.Tag]; ok && isTagMutation(cur, imgRef.Tag, digest, imgRef.Tag) {
			log.Warn().Msgf("SUSPICIOUS: %s — digest changed from %s to %s with the same tag. "+
				"Verify before accepting.", imageStr, cur, digest)
		}
		if at := strings.Index(imageStr, "@sha256:"); at >= 0 {
			newRef := retagPrefix(imageStr[:at], imgRef) + "@" + digest
			if bareDigest && imgRef.Tag != "" {
				newRef += " # " + imgRef.Tag
			}
			replacement = strings.ReplaceAll(replacement, imageStr, newRef)
		} else {
			replacement = replaceWithComment(replacement, imageStr, formatImageWithDigest(imgRef, digest))
		}
	}

	f.printDiff(file, string(content), replacement)

	if !f.DryRun && string(content) != replacement {
		if err := safeWriteFile(file, []byte(replacement), 0644); err != nil {
			return fmt.Errorf("failed to write %s: %w", file, err)
		}
	}
	return nil
}
