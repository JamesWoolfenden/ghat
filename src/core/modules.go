package core

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclwrite"
	"github.com/rs/zerolog/log"
	"github.com/zclconf/go-cty/cty"
	"golang.org/x/mod/semver"
)

// commitHashRe matches a short (7) or full (40) hexadecimal commit hash. Length
// alone is not enough: a branch named "develop" is also 7 characters long.
var commitHashRe = regexp.MustCompile(`^(?:[0-9a-f]{7}|[0-9a-f]{40})$`)

func (f *Flags) UpdateModule(file string) error {
	// Each rewritten source and the version it was pinned from, so every module
	// gets its own "#version" comment, not just the last one in the file.
	versions := map[string]string{}

	src, err := os.ReadFile(file)
	if err != nil {
		return fmt.Errorf("failed to read %s", file)
	}

	inFile, diags := hclwrite.ParseConfig(src, file, hcl.Pos{Line: 1, Column: 1})
	if inFile == nil {
		log.Warn().Str("file", file).Str("diags", diags.Error()).Msg("skipping unparseable HCL")
		return nil
	}

	root := inFile.Body()

	for _, block := range root.Blocks() {
		if block.Type() == "module" {
			current := GetVersion(block)

			source := GetStringValue(block, "source")

			myType, err := f.GetType(source)

			if err != nil {
				log.Info().Msgf("source type failure %s", source)
			} else {
				// Local variables: a failed update must not blank what an earlier
				// module in the file already recorded.
				newValue, version, err := f.UpdateSource(source, myType, current)
				if err != nil {
					log.Warn().Err(err).Str("source", source).Msg("failed to update module source, leaving unchanged")
				} else {
					block.Body().RemoveAttribute("version")
					block.Body().SetAttributeValue("source", cty.StringVal(newValue))
					if version != "" {
						versions[newValue] = version
					}
				}
			}
		}

		// FIX: Don't append blocks - they're already in the original file!
		// newBody.AppendBlock(block)  // REMOVE THIS LINE
	}

	var differ bool

	// FIX: Use inFile instead of outFile
	temp := string(inFile.Bytes())

	if len(versions) > 0 {
		lines := strings.Split(temp, "\n")

		for i, line := range lines {
			// Only a source attribute line: a quoted string elsewhere (another
			// attribute, a comment) must not be rewritten into one.
			if !strings.HasPrefix(strings.TrimSpace(line), "source") {
				continue
			}

			for newValue, version := range versions {
				find := "\"" + newValue + "\""
				if strings.Contains(line, find) {
					lines[i] = "  source = " + find + " #" + version

					break
				}
			}
		}

		temp = strings.Join(lines, "\n")
	}

	if string(src) != temp {
		differ = true
	}

	f.printDiff(file, string(src), temp)

	if differ && !f.DryRun {
		err := safeWriteFile(file, []byte(temp), FilePermissions)
		if err != nil {
			log.Info().Msgf("failed to write %s", file)
		}
	}

	return nil
}

func GetVersion(block *hclwrite.Block) string {
	version := GetStringValue(block, "version")
	if version == "" {
		return ""
	}

	constraints := []string{"=", "!", ">", ">", "~"}

	for _, constraint := range constraints {
		if strings.Contains(version, constraint) {
			version = ""
			log.Info().Msg("constraints not valid, using latest")
			continue
		}
	}

	if !strings.Contains(version, "v") && version != "" {
		version = "v" + version
	}

	return version
}

func GetStringValue(block *hclwrite.Block, attribute string) string {
	var Value string
	version := block.Body().GetAttribute(attribute)

	if (version != nil) && (len(version.Expr().BuildTokens(nil)) == 3) {
		Value = string(version.Expr().BuildTokens(nil)[1].Bytes)
	}
	return Value
}

func (f *Flags) UpdateModules() error {

	terraform, err := f.GetTF()

	if err != nil {
		return err
	}

	// contains a module?
	for _, file := range terraform {
		err = f.UpdateModule(file)
		if err != nil {
			return err
		}
	}

	return nil
}

func (f *Flags) GetTF() ([]string, error) {
	var terraform []string

	for _, match := range f.Entries {
		//for each file that is a terraform file
		if path.Ext(match) == ".tf" {
			terraform = append(terraform, match)
		}
	}

	return terraform, nil
}

func (f *Flags) GetType(module string) (string, error) {
	var moduleType string

	// handle local path
	absPath, _ := filepath.Abs(module)
	_, err := os.Stat(absPath)

	if err == nil {
		return "local", nil
	}

	if strings.Contains(module, "bitbucket.org") {
		return "bitbucket", nil
	}

	if strings.Contains(module, "s3::") {
		return "s3", nil
	}

	if strings.Contains(module, "gcs::") {
		return "gcs", nil
	}

	if strings.Contains(module, ".zip") || strings.Contains(module, "archive=") {
		return "archive", nil
	}

	// gitHub registry format and sub dirs
	splitter := strings.Split(module, "/")

	if len(splitter) == 3 && !strings.Contains(module, "git::") && !strings.Contains(module, "https:") {
		if strings.Contains(module, "github.com") {
			return "github", nil
		}

		return "registry", nil
	}

	if strings.Contains(module, "depth=") {
		return "shallow", nil
	}

	if strings.Contains(module, "git::") {
		return "git", nil
	}

	if strings.Contains(module, "hg::") {
		return "mercurial", nil
	}

	if strings.Contains(module, "//") {
		temp := strings.Split(module, "//")[0]
		return f.GetType(temp)
	}

	if _, err := os.Stat(module); os.IsNotExist(err) {
		return "local", fmt.Errorf("localpath not found %s", module)
	}

	return moduleType, err
}

func (f *Flags) UpdateSource(module string, moduleType string, version string) (string, string, error) {

	var newModule string

	var hash string

	var err error

	switch moduleType {
	case "git":
		{
			newModule := strings.TrimPrefix(module, "git::")

			splitter := strings.Split(newModule, "?ref=")

			root := splitter[0]

			if len(splitter) > 1 {
				existingRef := splitter[1]
				// If ?ref= is a bare 40-char commit SHA (already pinned by ghat),
				// clear version so GetGithubLatestHash is called and we get a real
				// tag name for the comment rather than writing #SHA.
				if len(existingRef) == 40 && strings.Trim(existingRef, "0123456789abcdefABCDEF") == "" {
					version = ""
				} else {
					version = existingRef
				}
			}

			if f.Update {
				if !strings.Contains(newModule, "github.com") {
					url, subdir := splitGitSubdir(root)
					sha, tag, err := f.latestRemoteTag(url)
					if err != nil {
						return "", "", err
					}

					return "git::" + url + subdir + "?ref=" + sha, tag, nil
				} else {
					hash, version, err := f.getGithubLatestHashFor(newModule, version)
					if err != nil {
						return "", "", err
					}

					return "git::" + root + "?ref=" + hash, version, nil
				}
			} else {
				if strings.Contains(newModule, "github.com") {
					if version != "" {
						hash, err = f.GetGithubHash(
							strings.TrimPrefix(newModule, "https://"),
							version,
						)
						if err != nil {
							return "", "", err
						}
					} else {
						hash, version, err = f.GetGithubLatestHash(newModule)
						if err != nil {
							return "", "", err
						}
					}
					return "git::" + root + "?ref=" + hash, version, nil
				}

				// Other git hosts: resolve the tag (or newest tag) from a clone.
				url, subdir := splitGitSubdir(root)
				if version != "" {
					sha, err := remoteTagSHA(url, version)
					if err != nil {
						return "", "", err
					}

					return "git::" + url + subdir + "?ref=" + sha, version, nil
				}

				sha, tag, err := f.latestRemoteTag(url)
				if err != nil {
					return "", "", err
				}

				return "git::" + url + subdir + "?ref=" + sha, tag, nil
			}
		}

	case "registry":
		{
			var subDir string

			subDirs := strings.Split(module, "//")

			if len(subDirs) == 2 {
				subDir = subDirs[1]
				module = subDirs[0]
			}

			splits := strings.Split(module, "/")

			if len(splits) != 3 {
				return "", "", fmt.Errorf("registry format should split 3 ways")
			}

			//e.g. jameswoolfenden/terraform-http-ip
			newModule := "github.com" + "/" + splits[0] + "/" + "terraform" + "-" + splits[2] + "-" + splits[1] + ".git"

			if subDir == "" {
				return f.UpdateGithubSource(version, newModule)
			}

			return f.WithSubDir(version, newModule, subDir)

		}

	case "github":
		{
			subDirs := strings.Split(module, "//")
			if len(subDirs) == 2 {
				subDir := subDirs[1]
				root := subDirs[0]

				// e.g. jameswoolfenden/terraform-http-ip
				newModule := root + ".git"

				return f.WithSubDir(version, newModule, subDir)
			}

			newModule = module + ".git"
			return f.UpdateGithubSource(version, newModule)
		}

	case "local", "shallow", "archive", "s3", "gcs", "mercurial":
		{
			log.Info().Msgf("module source is %s of type %s and cannot be updated", module, moduleType)
			return module, version, nil
		}

	default:
		{
			log.Info().Msgf("unknown module type encountered %s", moduleType)
		}
	}

	return newModule, version, nil
}

func (f *Flags) WithSubDir(version string, newModule string, subdir string) (string, string, error) {
	url, version, err := f.UpdateGithubSource(version, newModule)

	urlsplit := strings.Split(url, ".git")
	newUrl := urlsplit[0] + ".git" + "//" + subdir + urlsplit[1]

	return newUrl, version, err
}

func (f *Flags) UpdateGithubSource(version string, newModule string) (string, string, error) {
	var hash string

	current := version

	var err error

	if f.Update {
		hash, version, err = f.getGithubLatestHashFor(newModule, current)
		if err != nil {
			return "", "", err
		}
	} else {
		if version != "" {
			hash, err = f.GetGithubHash(newModule, version)
			if err != nil {
				// Tag not found — upgrade to latest available version.
				log.Warn().Str("module", newModule).Str("version", version).Msg("version tag not found, upgrading to latest")
				hash, version, err = f.getGithubLatestHashFor(newModule, current)
				if err != nil {
					return "", "", err
				}
			}
		} else {
			hash, version, err = f.getGithubLatestHashFor(newModule, current)
			if err != nil {
				return "", "", err
			}
		}
	}

	return "git::https://" + newModule + "?ref=" + hash, version, nil
}

func (f *Flags) GetGithubLatestHash(newModule string) (string, string, error) {
	return f.getGithubLatestHashFor(newModule, "")
}

// getGithubLatestHashFor resolves the newest tag of a GitHub module. current is
// the version the module uses now; a known advisory on it lifts the --stable
// cooldown so the fix is not delayed.
func (f *Flags) getGithubLatestHashFor(newModule, current string) (string, string, error) {
	name := strings.Split(newModule, "github.com/")

	if len(name) < 2 {
		return "", "", fmt.Errorf("modules string doesnt contain github.com")
	}

	action := strings.Split(name[1], ".git")
	if len(action) < 2 {
		return "", "", fmt.Errorf("modules string doesnt end in .git")
	}

	days := hookDays(GitHubPrefix+action[0], current, f.GitHubToken, f.Days)
	payload, err := latestTagDays(action[0], f.GitHubToken, days)

	if err != nil {
		return "", "", err
	}

	assertedPayload, ok := payload.(map[string]interface{})

	if !ok {
		return "", "", fmt.Errorf("type assertion failed")
	}

	version, ok := assertedPayload["name"].(string)

	if !ok {
		return "", "", fmt.Errorf("type assertion failed")
	}

	commit := assertedPayload["commit"].(map[string]interface{})

	hash := commit["sha"].(string)

	return hash, version, nil
}

func (f *Flags) GetGithubHash(newModule string, tag string) (string, error) {
	var hash string
	var url string
	var payload interface{}

	name := strings.Split(newModule, "github.com/")
	if len(name) < 2 {
		return "", fmt.Errorf("module %q does not contain a github.com/ path", newModule)
	}
	action := strings.Split(name[1], ".git")

	valid := semver.IsValid(tag)

	if valid {
		url = "https://api.github.com/repos/" + action[0] + "/git/ref/tags/" + tag

		// Use cached version if cache is available
		var err error
		if f.Cache != nil {
			payload, err = GetGithubBodyWithCache(f.GitHubToken, url, f.Cache)
		} else {
			payload, err = GetGithubBody(f.GitHubToken, url)
		}

		if err != nil {
			// retry as version is truncated
			if strings.Count(tag, ".") == 1 {
				tag = tag + ".0"
				url = "https://api.github.com/repos/" + action[0] + "/git/ref/tags/" + tag

				if f.Cache != nil {
					payload, err = GetGithubBodyWithCache(f.GitHubToken, url, f.Cache)
				} else {
					payload, err = GetGithubBody(f.GitHubToken, url)
				}

				if err != nil {
					log.Info().Msgf("failed to find tag %s", tag)
					return "", err
				}
			} else {
				log.Info().Msgf("failed to understand %s", tag)
				return "", err
			}
		}

		if payload == nil {
			return "", fmt.Errorf("received nil payload for tag %s", tag)
		}

		assertedPayload, ok := payload.(map[string]interface{})
		if !ok {
			return "", fmt.Errorf("unexpected payload type for tag %s: %T", tag, payload)
		}

		// GitHub API response structure:
		// For git/ref/tags endpoint, response is:
		// {
		//   "ref": "refs/tags/v0.3.12",
		//   "node_id": "...",
		//   "url": "...",
		//   "object": {
		//     "sha": "commit-hash",
		//     "type": "commit" or "tag",
		//     "url": "..."
		//   }
		// }

		object, ok := assertedPayload["object"].(map[string]interface{})
		if !ok {
			return "", fmt.Errorf("missing or invalid 'object' field in response for tag %s. Response: %+v", tag, assertedPayload)
		}

		// Get the type to determine if we need to dereference an annotated tag
		objectType, _ := object["type"].(string)
		sha, ok := object["sha"].(string)
		if !ok {
			return "", fmt.Errorf("missing or invalid 'sha' field in object for tag %s", tag)
		}

		// If it's an annotated tag, we need to dereference it to get the commit
		if objectType == "tag" {
			// Fetch the tag object to get the actual commit SHA
			tagUrl, _ := object["url"].(string)
			if tagUrl != "" {
				tagPayload, err := GetGithubBody(f.GitHubToken, tagUrl)
				if err == nil && tagPayload != nil {
					if tagMap, ok := tagPayload.(map[string]interface{}); ok {
						if tagObject, ok := tagMap["object"].(map[string]interface{}); ok {
							if commitSha, ok := tagObject["sha"].(string); ok {
								sha = commitSha
							}
						}
					}
				}
			}
		}

		hash = sha
	} else {
		if commitHashRe.MatchString(tag) {
			hash = tag
		} else {
			return "", fmt.Errorf("supplied hash is not a short or a long hash")
		}
	}

	return hash, nil
}
