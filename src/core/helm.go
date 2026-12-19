package core

import (
	"bytes"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/rs/zerolog/log"
)

// helmDigestFunc resolves an OCI chart version to its manifest digest and
// reports when the manifest was created (zero when unknown). A variable so
// tests can stub the registry.
var helmDigestFunc = func(f *Flags, repository, chart, version string) (string, time.Time, error) {
	ref := strings.TrimPrefix(repository, "oci://")
	if strings.HasPrefix(chart, "oci://") {
		ref = strings.TrimPrefix(chart, "oci://")
	} else if chart != "" {
		ref = strings.TrimSuffix(ref, "/") + "/" + chart
	}
	// OCI tags cannot contain "+", Helm writes "_" instead.
	ref += ":" + strings.ReplaceAll(version, "+", "_")

	parsed, err := name.ParseReference(ref)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("parse %q: %w", ref, err)
	}
	opts := []remote.Option{remote.WithAuthFromKeychain(authn.DefaultKeychain)}
	desc, err := remote.Get(parsed, opts...)
	if err != nil && f.GitHubToken != "" && parsed.Context().RegistryStr() == "ghcr.io" {
		opts = []remote.Option{remote.WithAuth(&authn.Bearer{Token: f.GitHubToken})}
		desc, err = remote.Get(parsed, opts...)
	}
	if err != nil {
		return "", time.Time{}, fmt.Errorf("resolve digest for %q: %w", ref, err)
	}

	// Best effort: the created time only matters for --stable.
	manifest, _ := v1.ParseManifest(bytes.NewReader(desc.Manifest))
	var cfg *v1.ConfigFile
	if img, err := desc.Image(); err == nil {
		cfg, _ = img.ConfigFile()
	}
	return desc.Digest.String(), helmCreatedTime(manifest, cfg), nil
}

// helmCreatedTime reads when a chart was published: the manifest's
// org.opencontainers.image.created annotation (helm push sets it; the chart's
// config blob is Chart.yaml metadata with no created field), falling back to
// the config's created. Zero when neither is usable.
func helmCreatedTime(m *v1.Manifest, cfg *v1.ConfigFile) time.Time {
	if m != nil {
		if s, ok := m.Annotations["org.opencontainers.image.created"]; ok {
			if t, err := time.Parse(time.RFC3339, s); err == nil {
				return t
			}
		}
	}
	if cfg != nil {
		return cfg.Created.Time
	}
	return time.Time{}
}

// helmVersionLineRe splits a "version: value # comment" line.
var helmVersionLineRe = regexp.MustCompile(`^(\s*(?:-\s+)?version:\s*)("[^"]*"|'[^']*'|[^\s#]+)(\s*)(#.*)?$`)

// UpdateHelms pins OCI Helm charts in all Helm files found in the entries.
func (f *Flags) UpdateHelms() error {
	for _, file := range f.GetHelmFiles() {
		if err := f.UpdateHelm(file); err != nil {
			if f.ContinueOnError {
				log.Warn().Err(err).Str("file", file).Msg("skipping file")
				continue
			}
			return err
		}
	}
	return nil
}

// GetHelmFiles returns the Helm chart files from the scanned entries.
func (f *Flags) GetHelmFiles() []string {
	var files []string
	for _, entry := range f.Entries {
		content, err := os.ReadFile(entry)
		if err != nil {
			continue
		}
		if IsHelmFile(entry, content) {
			files = append(files, entry)
		}
	}
	return files
}

// UpdateHelm pins the OCI charts of one Helm file by digest where the consuming
// tool is known to accept one (see helmDigestWritable). Everything else is left
// byte-identical.
func (f *Flags) UpdateHelm(file string) error {
	content, err := os.ReadFile(file)
	if err != nil {
		return fmt.Errorf("failed to read %s: %w", file, err)
	}

	lines := strings.Split(string(content), "\n")
	for _, ref := range AnalyzeHelm(file, content) {
		id := ref.Repository + "/" + ref.Chart
		switch {
		case !ref.IsOCI:
			log.Debug().Str("chart", id).Msg("helm chart is not OCI, no digest to pin")
			continue
		case !helmDigestWritable(ref.Source):
			log.Info().Str("chart", id).Str("source", string(ref.Source)).Msg("no verified digest syntax for this helm format, audit only")
			continue
		case ref.Suppressed:
			log.Info().Str("chart", id).Msg("skipping suppressed helm chart")
			continue
		}
		version, _, _ := strings.Cut(strings.TrimSpace(ref.Version), "@")
		if ref.Line < 1 || ref.Line > len(lines) || version == "" {
			log.Warn().Str("chart", id).Msg("helm chart has no version line to pin, skipping")
			continue
		}
		if ref.IsRange {
			log.Warn().Str("chart", id).Str("version", version).Msg("helm chart version is a range, not pinning")
			continue
		}

		digest, created, err := helmDigestFunc(f, ref.Repository, ref.Chart, version)
		if err != nil {
			log.Warn().Err(err).Str("chart", id).Msg("failed to get digest, skipping")
			continue
		}

		if ref.IsDigestPinned {
			if digest == ref.Digest {
				continue
			}
			if f.keepMovedTag(id+":"+version, ref.Digest, digest, "") {
				continue
			}
		} else if f.Stable != nil && *f.Stable > 0 {
			switch {
			case created.IsZero():
				log.Warn().Str("chart", id).Str("version", version).Msg("--stable could not be applied to this chart: no creation time found, pinning it anyway")
			case time.Since(created) < time.Duration(*f.Stable)*24*time.Hour:
				log.Info().Str("chart", id).Str("version", version).Msg("chart version is inside the --stable cooldown, skipping")
				continue
			}
		}

		pinRef := ref
		pinRef.Version = version
		_, value := helmDigestForm(ref.Source, pinRef, digest)
		if value == "" {
			continue
		}
		lines[ref.Line-1] = rewriteHelmVersionLine(lines[ref.Line-1], value, version)
	}

	replacement := strings.Join(lines, "\n")
	f.printDiff(file, string(content), replacement)

	if !f.DryRun && string(content) != replacement {
		if err := safeWriteFile(file, []byte(replacement), 0644); err != nil {
			return fmt.Errorf("failed to write %s: %w", file, err)
		}
	}
	return nil
}

// rewriteHelmVersionLine swaps the value of a "version:" line for value in
// double quotes, keeping indentation, line ending and any comment; without one
// it adds "# <version>".
func rewriteHelmVersionLine(line, value, version string) string {
	body, cr := strings.CutSuffix(line, "\r")
	m := helmVersionLineRe.FindStringSubmatch(body)
	if m == nil {
		return line
	}
	comment := m[4]
	sep := m[3]
	if comment == "" {
		sep, comment = " ", "# "+version
	} else if sep == "" {
		sep = " "
	}
	out := m[1] + `"` + value + `"` + sep + comment
	if cr {
		out += "\r"
	}
	return out
}
