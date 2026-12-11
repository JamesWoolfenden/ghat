package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/jameswoolfenden/ghat/src/core"
	"github.com/jameswoolfenden/ghat/src/lsp"
	"github.com/jameswoolfenden/ghat/src/version"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/urfave/cli/v2"
	"moul.io/banner"
)

// jsonReport is the --json report: set in Before, filled by the command, and
// written as the only stdout output when the command returns.
var jsonReport *core.Report

func main() {
	zerolog.SetGlobalLevel(zerolog.InfoLevel)
	log.Logger = log.Output(zerolog.ConsoleWriter{Out: os.Stderr})

	var myFlags core.Flags

	app := &cli.App{
		EnableBashCompletion: true,
		Copyright:            "James Woolfenden",
		Flags: []cli.Flag{
			&cli.BoolFlag{
				Name:  "quiet",
				Usage: "suppress banner and log output (useful in pre-commit hooks)",
			},
			&cli.BoolFlag{
				Name:  "json",
				Usage: "write one JSON report on stdout (findings, changes, warnings, errors) instead of text",
			},
		},
		Before: func(c *cli.Context) error {
			if c.Bool("json") && c.Args().First() != "lsp" {
				name := c.Args().First()
				if cmd := c.App.Command(name); cmd != nil {
					name = cmd.Name
				}
				jsonReport = core.NewReport(name)
				// Warnings and errors are kept in the report with their fields;
				// the console log still goes to stderr unless --quiet.
				var w io.Writer = jsonReport.LogWriter()
				if !c.Bool("quiet") {
					w = zerolog.MultiLevelWriter(zerolog.ConsoleWriter{Out: os.Stderr}, w)
				}
				log.Logger = zerolog.New(w).With().Timestamp().Logger()
				return nil
			}
			// The lsp subcommand speaks JSON-RPC over stdout; any banner
			// or log output there would corrupt the stream.
			if c.Bool("quiet") || c.Args().First() == "lsp" {
				log.Logger = zerolog.Nop()
				return nil
			}
			// Banner and version go to stderr: stdout is reserved for command
			// output, which --json and --sarif make machine-readable.
			fmt.Fprintln(os.Stderr, banner.Inline("ghat"))
			fmt.Fprintln(os.Stderr, "version:", version.Version)
			return nil
		},
		Commands: []*cli.Command{
			{
				Name:      "version",
				Aliases:   []string{"v"},
				Usage:     "Outputs the application version",
				UsageText: "ghat version",
				Action: func(*cli.Context) error {
					fmt.Println(version.Version)

					return nil
				},
			},
			{
				Name:      "stun",
				Aliases:   []string{"t"},
				Usage:     "updates Gitlab versions for hashes",
				UsageText: "ghat stun",
				Action: func(c *cli.Context) error {
					myFlags.Directory = c.String("directory")
					myFlags.DryRun = c.Bool("dry-run")

					if c.IsSet("stable") {
						stable := c.Uint("stable")
						myFlags.Days = &stable
					}

					myFlags.PinOnly = c.Bool("pin-only")
					myFlags.AcceptMovedTags = c.Bool("accept-moved-tags")
					myFlags.Exclude = c.String("exclude")

					myFlags.Report = jsonReport
					return myFlags.Action("stun")
				},
				Flags: []cli.Flag{
					pinOnlyFlag(),
					acceptMovedTagsFlag(),
					&cli.StringFlag{
						Name:     "directory",
						Aliases:  []string{"d"},
						Usage:    "repository Destination",
						Value:    ".",
						Category: "files",
					},
					&cli.StringFlag{
						Name:     "exclude",
						Usage:    "regex pattern; matching scanned paths are skipped",
						Category: "files",
					},
					&cli.UintFlag{
						Name:        "stable",
						Aliases:     []string{"s"},
						Usage:       "days to wait for stabilisation of release",
						Value:       0,
						DefaultText: "0",
						Category:    "delay",
					},
					&cli.BoolFlag{
						Name:    "dry-run",
						Aliases: []string{"dryrun"},
						Usage:   "show but don't write changes",
						Value:   false,
					},
				},
			},
			{
				Name:      "swipe",
				Aliases:   []string{"w"},
				Usage:     "updates Terraform module versions with versioned hashes",
				UsageText: "ghat swipe",
				Action: func(c *cli.Context) error {
					applyStable(c, &myFlags)

					myFlags.Report = jsonReport
					return myFlags.Action("swipe")
				},
				Flags: []cli.Flag{
					stableFlag(),
					&cli.StringFlag{
						Name:        "file",
						Aliases:     []string{"f"},
						Usage:       "module file to parse",
						Destination: &myFlags.File,
						Category:    "files",
					},
					&cli.StringFlag{
						Name:        "directory",
						Aliases:     []string{"d"},
						Usage:       "Destination to update modules",
						Value:       ".",
						Destination: &myFlags.Directory,
						Category:    "files",
					},
					&cli.StringFlag{
						Name:        "exclude",
						Usage:       "regex pattern; matching scanned paths are skipped",
						Destination: &myFlags.Exclude,
						Category:    "files",
					},
					&cli.BoolFlag{
						Name:        "update",
						Usage:       "update to latest module available",
						Destination: &myFlags.Update,
						Value:       false,
					},
					&cli.BoolFlag{
						Name:        "dry-run",
						Aliases:     []string{"dryrun"},
						Usage:       "show but don't write changes",
						Destination: &myFlags.DryRun,
						Value:       false,
					},
					&cli.StringFlag{
						Name:        "token",
						Aliases:     []string{"t"},
						Usage:       "Github PAT token",
						Destination: &myFlags.GitHubToken,
						Category:    "authentication",
						EnvVars:     []string{"GITHUB_TOKEN", "GITHUB_API"},
					},
				},
			},
			{
				Name:      "sift",
				Aliases:   []string{"p"},
				Usage:     "updates pre-commit version with hashes",
				UsageText: "ghat sift",
				Action: func(c *cli.Context) error {
					applyStable(c, &myFlags)

					myFlags.Report = jsonReport
					return myFlags.Action("sift")
				},
				Flags: []cli.Flag{
					stableFlag(),
					&cli.StringFlag{
						Name:        "directory",
						Aliases:     []string{"d"},
						Usage:       "Destination to update modules",
						Destination: &myFlags.Directory,
						Category:    "files",
					},
					&cli.StringFlag{
						Name:        "file",
						Aliases:     []string{"f"},
						Usage:       "Specific pre-commit config file to update",
						Destination: &myFlags.File,
						Category:    "files",
					},
					&cli.StringFlag{
						Name:        "exclude",
						Usage:       "regex pattern; matching scanned paths are skipped",
						Destination: &myFlags.Exclude,
						Category:    "files",
					},
					&cli.BoolFlag{
						Name:        "dry-run",
						Aliases:     []string{"dryrun"},
						Usage:       "show but don't write changes",
						Destination: &myFlags.DryRun,
						Value:       false,
					},
					&cli.StringFlag{
						Name:        "token",
						Aliases:     []string{"t"},
						Usage:       "Github PAT token",
						Destination: &myFlags.GitHubToken,
						Category:    "authentication",
						EnvVars:     []string{"GITHUB_TOKEN", "GITHUB_API"},
					},
				},
			},
			shakeCmd,
			cacheCmd,
			swotCmd,
			hardenCmd,
			kubeCmd,
			dockCmd,
			subCmd,
			sweepCmd,
			auditCmd,
			checkCmd,
			orgCmd,
			lspCmd,
		},
		Name:     "ghat",
		Usage:    "Update GHA dependencies",
		Compiled: time.Time{},
		Authors:  []*cli.Author{{Name: "James Woolfenden", Email: "jim.wolf@duck.com"}},
		Version:  version.Version,
	}
	sort.Sort(cli.FlagsByName(app.Flags))
	sort.Sort(cli.CommandsByName(app.Commands))
	rejectPositionalArgs(app.Commands)

	// Exit codes are decided here, after any --json report is written.
	app.ExitErrHandler = func(*cli.Context, error) {}
	os.Exit(finish(app.Run(os.Args)))
}

// finish writes the --json report, reports err and returns the exit code: the
// code of a cli.Exit error, otherwise 1 for any error and 0 for none.
func finish(err error) int {
	code := 0
	msg := ""
	if err != nil {
		code = 1
		var ec cli.ExitCoder
		if errors.As(err, &ec) {
			code = ec.ExitCode()
		}
		msg = err.Error()
	}

	if jsonReport != nil {
		jsonReport.AddError(msg)
		if werr := jsonReport.WriteJSON(os.Stdout); werr != nil {
			fmt.Fprintf(os.Stderr, "ghat failure: writing JSON: %v\n", werr)
			return 2
		}
		if msg != "" {
			fmt.Fprintf(os.Stderr, "ghat failure: %s\n", msg)
		}
		return code
	}

	if msg != "" {
		// --quiet (and lsp) swap in a Nop logger, which would make a failure
		// exit with no message at all; always surface the error on stderr.
		if log.Logger.GetLevel() == zerolog.Disabled {
			fmt.Fprintf(os.Stderr, "ghat failure: %s\n", msg)
		} else {
			log.Error().Err(err).Msg("ghat failure")
		}
	}
	return code
}

// Add these flags to your CLI commands (swot, swipe, sift)

// stableFlag is the --stable cooldown flag shared by the pinners.
func stableFlag() *cli.UintFlag {
	return &cli.UintFlag{
		Name:        "stable",
		Aliases:     []string{"s"},
		Usage:       "days to wait for stabilisation of release",
		Value:       0,
		DefaultText: "0",
		Category:    "delay",
	}
}

// pinOnlyFlag is --pin-only: pin what is written without moving to a newer
// version. Images with an explicit tag move to the newest release by default,
// like Actions do, so the image commands need the opt-out.
func pinOnlyFlag() *cli.BoolFlag {
	return &cli.BoolFlag{
		Name:  "pin-only",
		Usage: "pin current tag to SHA without checking for upgrades",
	}
}

// acceptMovedTagsFlag is --accept-moved-tags. By default a pinned tag that now
// resolves to a different commit or digest keeps its old pin and the run fails.
func acceptMovedTagsFlag() *cli.BoolFlag {
	return &cli.BoolFlag{
		Name:  "accept-moved-tags",
		Usage: "write the new pin when a pinned tag has moved upstream (default: keep the old pin and fail)",
	}
}

// applyStable sets the cooldown only when --stable was given, so a command run
// without it behaves exactly as before.
func applyStable(c *cli.Context, f *core.Flags) {
	if c.IsSet("stable") {
		days := c.Uint("stable")
		f.Days = &days
	}
}

var hardenCmd = &cli.Command{
	Name:  "harden",
	Usage: "applies mechanical workflow hardening (persist-credentials, cache-mode) and reports findings needing a decision",
	Flags: []cli.Flag{
		&cli.StringFlag{Name: "directory", Aliases: []string{"d"}, Usage: "Directory to scan for workflow files"},
		&cli.StringFlag{Name: "file", Aliases: []string{"f"}, Usage: "Specific workflow file to harden"},
		&cli.StringFlag{Name: "exclude", Usage: "regex pattern; matching scanned paths are skipped"},
		&cli.BoolFlag{Name: "dry-run", Aliases: []string{"dryrun"}, Usage: "Show changes without modifying files"},
	},
	Action: func(c *cli.Context) error {
		myFlags := core.NewFlags()
		myFlags.Report = jsonReport
		myFlags.Directory = c.String("directory")
		myFlags.File = c.String("file")
		myFlags.Exclude = c.String("exclude")
		myFlags.DryRun = c.Bool("dry-run")

		return myFlags.Action(core.ActionHarden)
	},
}

// Example for the swot command:
var swotCmd = &cli.Command{
	Name:    "swot",
	Aliases: []string{"a"},
	Usage:   "updates GHA versions for hashes",
	Flags: []cli.Flag{
		&cli.StringFlag{
			Name:    "directory",
			Aliases: []string{"d"},
			Usage:   "Directory to scan for workflow files",
		},
		&cli.StringFlag{
			Name:    "file",
			Aliases: []string{"f"},
			Usage:   "Specific workflow file to update",
		},
		&cli.StringFlag{
			Name:  "exclude",
			Usage: "regex pattern; matching scanned paths are skipped",
		},
		&cli.BoolFlag{
			Name:    "dry-run",
			Aliases: []string{"dryrun"},
			Usage:   "Show changes without modifying files",
		},
		&cli.BoolFlag{
			Name:  "continue-on-error",
			Usage: "Continue processing files even if errors occur",
		},
		&cli.UintFlag{
			Name:  "stable",
			Usage: "Use releases from N days ago (more stable)",
		},
		// NEW CACHE FLAGS
		&cli.BoolFlag{
			Name:  "no-cache",
			Usage: "Disable caching of API responses",
		},
		&cli.DurationFlag{
			Name:  "cache-ttl",
			Usage: "Cache time-to-live (e.g., 24h, 1h30m)",
			Value: 24 * time.Hour,
		},
		&cli.BoolFlag{
			Name:  "clear-cache",
			Usage: "Clear the cache before running",
		},
		&cli.BoolFlag{
			Name:  "pin-only",
			Usage: "pin current tag to SHA without checking for upgrades",
		},
		acceptMovedTagsFlag(),
		&cli.BoolFlag{
			Name:  "pr",
			Usage: "commit changes to a branch and open a pull request; exits non-zero if changes were needed",
		},
		&cli.BoolFlag{
			Name:  "auto-merge",
			Usage: "enable auto-merge on the created PR (requires repo setting to be on)",
		},
		&cli.StringFlag{
			Name:  "branch",
			Usage: "branch name for the pinning PR",
			Value: "ghat/pin-dependencies",
		},
		&cli.StringFlag{
			Name:     "pr-token",
			Usage:    "PAT for creating PRs (defaults to $GITHUB_TOKEN)",
			Category: "authentication",
		},
		&cli.DurationFlag{
			Name:  "timeout",
			Usage: "HTTP timeout for GitHub API calls (e.g. 30s, 2m)",
			Value: 30 * time.Second,
		},
	},
	Action: func(c *cli.Context) error {
		myFlags := core.NewFlags()
		myFlags.Report = jsonReport
		myFlags.Directory = c.String("directory")
		myFlags.File = c.String("file")
		myFlags.Exclude = c.String("exclude")
		myFlags.DryRun = c.Bool("dry-run")
		myFlags.ContinueOnError = c.Bool("continue-on-error")
		myFlags.PinOnly = c.Bool("pin-only")
		myFlags.AcceptMovedTags = c.Bool("accept-moved-tags")
		myFlags.GitHubToken = githubToken()
		myFlags.HTTPTimeout = c.Duration("timeout")

		stable := c.Uint("stable")
		myFlags.Days = &stable

		myFlags.CacheEnabled = !c.Bool("no-cache")
		myFlags.CacheTTL = c.Duration("cache-ttl")

		if err := myFlags.InitializeCache(); err != nil {
			return fmt.Errorf("failed to initialize cache: %w", err)
		}

		if c.Bool("clear-cache") && myFlags.Cache != nil {
			if err := myFlags.Cache.Clear(); err != nil {
				log.Warn().Err(err).Msg("Failed to clear cache")
			} else {
				log.Info().Msg("Cache cleared")
			}
		}

		defer func() {
			if myFlags.Cache != nil && myFlags.Cache.IsEnabled() {
				count, size, err := myFlags.Cache.Stats()
				if err == nil {
					log.Info().Int("entries", count).Int64("size_bytes", size).Msg("Cache statistics")
				}
			}
		}()

		if err := myFlags.Action("swot"); err != nil {
			return err
		}

		if !c.Bool("pr") {
			return nil
		}

		myFlags.OpenPR = true
		myFlags.AutoMerge = c.Bool("auto-merge")
		myFlags.Branch = c.String("branch")
		myFlags.PRToken = c.String("pr-token")
		if myFlags.PRToken == "" {
			myFlags.PRToken = myFlags.GitHubToken
		}

		dir := myFlags.Directory
		if dir == "" {
			dir = "."
		}
		prURL, changed, err := myFlags.CreateLocalPR(dir)
		if err != nil {
			return fmt.Errorf("PR creation failed: %w", err)
		}
		if changed {
			if prURL != "" {
				return fmt.Errorf("changes pinned — PR: %s", prURL)
			}
			return fmt.Errorf("changes required — re-run with --pr to open a fix PR")
		}
		return nil
	},
}

// Add similar flags to swipe and sift commands
var shakeCmd = &cli.Command{
	Name:    "shake",
	Aliases: []string{"k"},
	Usage:   "updates Terraform provider versions to latest",
	Flags: []cli.Flag{
		stableFlag(),
		&cli.StringFlag{
			Name:    "directory",
			Aliases: []string{"d"},
			Usage:   "Directory to scan for Terraform files",
			Value:   ".",
		},
		&cli.StringFlag{
			Name:    "file",
			Aliases: []string{"f"},
			Usage:   "Specific Terraform file to update",
		},
		&cli.StringFlag{
			Name:  "exclude",
			Usage: "regex pattern; matching scanned paths are skipped",
		},
		&cli.BoolFlag{
			Name:    "dry-run",
			Aliases: []string{"dryrun"},
			Usage:   "Show changes without modifying files",
		},
		&cli.BoolFlag{
			Name:  "continue-on-error",
			Usage: "Continue processing files even if errors occur",
		},
	},
	Action: func(c *cli.Context) error {
		myFlags := core.NewFlags()
		myFlags.Report = jsonReport
		myFlags.Directory = c.String("directory")
		myFlags.File = c.String("file")
		myFlags.Exclude = c.String("exclude")
		myFlags.DryRun = c.Bool("dry-run")
		myFlags.ContinueOnError = c.Bool("continue-on-error")
		applyStable(c, myFlags)

		return myFlags.Action("shake")
	},
}

var cacheCmd = &cli.Command{
	Name:  "cache",
	Usage: "Manage API response cache",
	Subcommands: []*cli.Command{
		{
			Name:  "clear",
			Usage: "Clear all cached entries",
			Action: func(c *cli.Context) error {
				cache, err := core.NewCache(24*time.Hour, true)
				if err != nil {
					return err
				}

				if err := cache.Clear(); err != nil {
					return fmt.Errorf("failed to clear cache: %w", err)
				}

				log.Info().Msg("✓ Cache cleared successfully")
				return nil
			},
		},
		{
			Name:  "stats",
			Usage: "Show cache statistics",
			Action: func(c *cli.Context) error {
				cache, err := core.NewCache(24*time.Hour, true)
				if err != nil {
					return err
				}

				count, size, err := cache.Stats()
				if err != nil {
					return fmt.Errorf("failed to get cache stats: %w", err)
				}

				fmt.Printf("📊 Cache Statistics:\n")
				fmt.Printf("   Entries: %d\n", count)
				fmt.Printf("   Size:    %s\n", formatBytes(size))

				return nil
			},
		},
		{
			Name:  "clean",
			Usage: "Remove expired cache entries",
			Action: func(c *cli.Context) error {
				cache, err := core.NewCache(24*time.Hour, true)
				if err != nil {
					return err
				}

				if err := cache.ClearExpired(); err != nil {
					return fmt.Errorf("failed to clean cache: %w", err)
				}

				count, size, err := cache.Stats()
				if err != nil {
					return fmt.Errorf("failed to get cache stats: %w", err)
				}

				log.Info().
					Int("entries", count).
					Int64("size_bytes", size).
					Msg("✓ Cache cleaned")

				return nil
			},
		},
	},
}

var kubeCmd = &cli.Command{
	Name:    "kube",
	Aliases: []string{"k8s"},
	Usage:   "pins container images in Kubernetes manifests to SHA digests",
	Flags: []cli.Flag{
		pinOnlyFlag(),
		acceptMovedTagsFlag(),
		stableFlag(),
		&cli.StringFlag{
			Name:    "directory",
			Aliases: []string{"d"},
			Usage:   "directory to scan for Kubernetes manifests",
			Value:   ".",
		},
		&cli.StringFlag{
			Name:    "file",
			Aliases: []string{"f"},
			Usage:   "specific manifest file to update",
		},
		&cli.StringFlag{
			Name:  "exclude",
			Usage: "regex pattern; matching scanned paths are skipped",
		},
		&cli.BoolFlag{
			Name:    "dry-run",
			Aliases: []string{"dryrun"},
			Usage:   "show changes without modifying files",
		},
		&cli.BoolFlag{
			Name:  "continue-on-error",
			Usage: "continue processing files even if errors occur",
		},
	},
	Action: func(c *cli.Context) error {
		myFlags := core.NewFlags()
		myFlags.Report = jsonReport
		myFlags.Directory = c.String("directory")
		myFlags.File = c.String("file")
		myFlags.Exclude = c.String("exclude")
		myFlags.DryRun = c.Bool("dry-run")
		myFlags.ContinueOnError = c.Bool("continue-on-error")
		myFlags.GitHubToken = githubToken()
		applyStable(c, myFlags)
		myFlags.PinOnly = c.Bool("pin-only")
		myFlags.AcceptMovedTags = c.Bool("accept-moved-tags")

		if myFlags.File == "" {
			var err error
			myFlags.Entries, err = core.GetFiles(myFlags.Directory)
			if err != nil {
				return fmt.Errorf("failed to scan directory: %w", err)
			}
		}

		return myFlags.Action("kube")
	},
}

var dockCmd = &cli.Command{
	Name:    "dock",
	Aliases: []string{"df"},
	Usage:   "pins Dockerfile FROM and COPY --from images to SHA digests",
	Flags: []cli.Flag{
		pinOnlyFlag(),
		acceptMovedTagsFlag(),
		stableFlag(),
		&cli.StringFlag{
			Name:    "directory",
			Aliases: []string{"d"},
			Usage:   "directory to scan for Dockerfiles",
			Value:   ".",
		},
		&cli.StringFlag{
			Name:    "file",
			Aliases: []string{"f"},
			Usage:   "specific Dockerfile to update",
		},
		&cli.StringFlag{
			Name:  "exclude",
			Usage: "regex pattern; matching scanned paths are skipped",
		},
		&cli.BoolFlag{
			Name:    "dry-run",
			Aliases: []string{"dryrun"},
			Usage:   "show changes without modifying files",
		},
		&cli.BoolFlag{
			Name:  "continue-on-error",
			Usage: "continue processing files even if errors occur",
		},
	},
	Action: func(c *cli.Context) error {
		myFlags := core.NewFlags()
		myFlags.Report = jsonReport
		myFlags.Directory = c.String("directory")
		myFlags.File = c.String("file")
		myFlags.Exclude = c.String("exclude")
		myFlags.DryRun = c.Bool("dry-run")
		myFlags.ContinueOnError = c.Bool("continue-on-error")
		myFlags.GitHubToken = githubToken()
		applyStable(c, myFlags)
		myFlags.PinOnly = c.Bool("pin-only")
		myFlags.AcceptMovedTags = c.Bool("accept-moved-tags")

		if myFlags.File == "" {
			var err error
			myFlags.Entries, err = core.GetFiles(myFlags.Directory)
			if err != nil {
				return fmt.Errorf("failed to scan directory: %w", err)
			}
		}

		return myFlags.Action("dock")
	},
}

var subCmd = &cli.Command{
	Name:      "sub",
	Aliases:   []string{"m"},
	Usage:     "updates git submodule pins to latest tagged release SHA",
	UsageText: "ghat sub -d .",
	Flags: []cli.Flag{
		stableFlag(),
		&cli.StringFlag{
			Name:    "directory",
			Aliases: []string{"d"},
			Usage:   "repository containing .gitmodules",
			Value:   ".",
		},
		&cli.BoolFlag{
			Name:    "dry-run",
			Aliases: []string{"dryrun"},
			Usage:   "show changes without modifying the index",
		},
		&cli.BoolFlag{
			Name:  "continue-on-error",
			Usage: "continue processing submodules even if one fails",
		},
		&cli.StringFlag{
			Name:  "exclude",
			Usage: "regex pattern; matching scanned paths are skipped",
		},
		&cli.StringFlag{
			Name:     "token",
			Aliases:  []string{"t"},
			Usage:    "GitHub PAT token",
			Category: "authentication",
			EnvVars:  []string{"GITHUB_TOKEN", "GITHUB_API"},
		},
	},
	Action: func(c *cli.Context) error {
		myFlags := core.NewFlags()
		myFlags.Report = jsonReport
		myFlags.Directory = c.String("directory")
		myFlags.DryRun = c.Bool("dry-run")
		myFlags.ContinueOnError = c.Bool("continue-on-error")
		myFlags.Exclude = c.String("exclude")
		myFlags.GitHubToken = c.String("token")
		applyStable(c, myFlags)

		return myFlags.Action(core.ActionSub)
	},
}

var sweepCmd = &cli.Command{
	Name:      "all",
	Aliases:   []string{"sweep"},
	Usage:     "runs every pinner (GHA, GitLab, pre-commit, Terraform, Kubernetes, Dockerfiles) against a directory",
	UsageText: "ghat all -d .",
	Flags: []cli.Flag{
		&cli.StringFlag{
			Name:    "directory",
			Aliases: []string{"d"},
			Usage:   "directory to scan",
			Value:   ".",
		},
		&cli.BoolFlag{
			Name:    "dry-run",
			Aliases: []string{"dryrun"},
			Usage:   "show changes without modifying files",
		},
		&cli.BoolFlag{
			Name:  "continue-on-error",
			Usage: "continue processing files even if errors occur",
		},
		&cli.StringFlag{
			Name:  "exclude",
			Usage: "regex pattern; matching scanned paths are skipped",
		},
		&cli.UintFlag{
			Name:  "stable",
			Usage: "use releases from N days ago (more stable)",
		},
		&cli.BoolFlag{
			Name:  "update",
			Usage: "update Terraform modules to latest available",
		},
		&cli.StringFlag{
			Name:     "token",
			Aliases:  []string{"t"},
			Usage:    "GitHub PAT token",
			Category: "authentication",
			EnvVars:  []string{"GITHUB_TOKEN", "GITHUB_API"},
		},
		&cli.BoolFlag{
			Name:  "no-cache",
			Usage: "disable caching of API responses",
		},
		&cli.DurationFlag{
			Name:  "cache-ttl",
			Usage: "cache time-to-live (e.g., 24h, 1h30m)",
			Value: 24 * time.Hour,
		},
		&cli.BoolFlag{
			Name:  "pin-only",
			Usage: "pin current tag to SHA without checking for upgrades",
		},
		acceptMovedTagsFlag(),
		&cli.BoolFlag{
			Name:  "pr",
			Usage: "commit changes to a branch and open a pull request; exits non-zero if changes were needed",
		},
		&cli.BoolFlag{
			Name:  "auto-merge",
			Usage: "enable auto-merge on the created PR (requires repo setting to be on)",
		},
		&cli.StringFlag{
			Name:  "branch",
			Usage: "branch name for the pinning PR",
			Value: "ghat/pin-dependencies",
		},
		&cli.StringFlag{
			Name:     "pr-token",
			Usage:    "PAT for creating PRs (defaults to $GITHUB_TOKEN)",
			Category: "authentication",
		},
		&cli.DurationFlag{
			Name:  "timeout",
			Usage: "HTTP timeout for GitHub API calls (e.g. 30s, 2m)",
			Value: 30 * time.Second,
		},
	},
	Action: func(c *cli.Context) error {
		myFlags := core.NewFlags()
		myFlags.Report = jsonReport
		myFlags.Directory = c.String("directory")
		myFlags.DryRun = c.Bool("dry-run")
		myFlags.ContinueOnError = c.Bool("continue-on-error")
		myFlags.Exclude = c.String("exclude")
		myFlags.Update = c.Bool("update")
		myFlags.PinOnly = c.Bool("pin-only")
		myFlags.AcceptMovedTags = c.Bool("accept-moved-tags")
		myFlags.GitHubToken = c.String("token")
		myFlags.HTTPTimeout = c.Duration("timeout")

		stable := c.Uint("stable")
		myFlags.Days = &stable

		myFlags.CacheEnabled = !c.Bool("no-cache")
		myFlags.CacheTTL = c.Duration("cache-ttl")

		if err := myFlags.InitializeCache(); err != nil {
			return fmt.Errorf("failed to initialize cache: %w", err)
		}

		if err := myFlags.Action(core.ActionSweep); err != nil {
			return err
		}

		if !c.Bool("pr") {
			return nil
		}

		myFlags.OpenPR = true
		myFlags.AutoMerge = c.Bool("auto-merge")
		myFlags.Branch = c.String("branch")
		myFlags.PRToken = c.String("pr-token")
		if myFlags.PRToken == "" {
			myFlags.PRToken = myFlags.GitHubToken
		}

		dir := myFlags.Directory
		if dir == "" {
			dir = "."
		}
		prURL, changed, err := myFlags.CreateLocalPR(dir)
		if err != nil {
			return fmt.Errorf("PR creation failed: %w", err)
		}
		if changed {
			if prURL != "" {
				return fmt.Errorf("changes pinned — PR: %s", prURL)
			}
			return fmt.Errorf("changes required — re-run with --pr to open a fix PR")
		}
		return nil
	},
}

var auditCmd = &cli.Command{
	Name:      "audit",
	Aliases:   []string{"sc"},
	Usage:     "scores your dependencies (go.mod, GHA uses:, pre-commit, Terraform, npm, PyPI, Cargo, RubyGems) on supply-chain hygiene",
	UsageText: "ghat audit -d . [--source go,gha,pre-commit,terraform,npm,pypi,cargo,gem] [--deep]",
	Flags: []cli.Flag{
		&cli.StringFlag{
			Name:    "directory",
			Aliases: []string{"d"},
			Usage:   "directory to scan for dependency manifests",
			Value:   ".",
		},
		&cli.BoolFlag{
			Name:  "deep",
			Usage: "audit transitive Go dependencies (go list -m all) instead of direct only",
		},
		&cli.StringSliceFlag{
			Name:    "source",
			Aliases: []string{"s"},
			Usage:   "dependency sources to audit (go, gha, pre-commit, terraform); repeat or comma-separate; default all",
		},
		&cli.StringSliceFlag{
			Name:  "registry",
			Usage: "extra package registry host a lockfile or index may point at (e.g. artifactory.example.com); repeat or comma-separate",
		},
		&cli.StringFlag{
			Name:  "exclude",
			Usage: "regex pattern; matching scanned paths are skipped",
		},
		&cli.StringFlag{
			Name:     "token",
			Aliases:  []string{"t"},
			Usage:    "GitHub PAT token",
			Category: "authentication",
			EnvVars:  []string{"GITHUB_TOKEN", "GITHUB_API"},
		},
		&cli.BoolFlag{
			Name:  "no-cache",
			Usage: "disable caching of API responses",
		},
		&cli.DurationFlag{
			Name:  "cache-ttl",
			Usage: "cache time-to-live (e.g., 24h, 1h30m)",
			Value: 24 * time.Hour,
		},
		&cli.DurationFlag{
			Name:  "timeout",
			Usage: "HTTP timeout for GitHub API calls (e.g. 30s, 2m)",
			Value: 30 * time.Second,
		},
	},
	Action: func(c *cli.Context) error {
		myFlags := core.NewFlags()
		myFlags.Report = jsonReport
		myFlags.Directory = c.String("directory")
		myFlags.Deep = c.Bool("deep")
		myFlags.Sources = c.StringSlice("source")
		myFlags.AllowedRegistries = c.StringSlice("registry")
		myFlags.Exclude = c.String("exclude")
		myFlags.GitHubToken = c.String("token")
		myFlags.CacheEnabled = !c.Bool("no-cache")
		myFlags.CacheTTL = c.Duration("cache-ttl")
		myFlags.HTTPTimeout = c.Duration("timeout")

		if err := myFlags.InitializeCache(); err != nil {
			return fmt.Errorf("failed to initialize cache: %w", err)
		}

		return myFlags.Action(core.ActionAudit)
	},
}

var checkCmd = &cli.Command{
	Name:      "check",
	Usage:     "read-only: verifies every pin (unpinned refs, moved tags, imposter commits, cooldown, advisories) and exits non-zero on findings",
	UsageText: "ghat check -d . [--offline] [--stable N] [--fail-on error|warning|note] [--json|--sarif]",
	Flags: []cli.Flag{
		&cli.StringFlag{Name: "directory", Aliases: []string{"d"}, Usage: "directory to scan", Value: "."},
		&cli.StringFlag{Name: "file", Aliases: []string{"f"}, Usage: "check a single file (overrides --directory)"},
		&cli.StringFlag{Name: "exclude", Usage: "regex pattern; matching scanned paths are skipped"},
		&cli.BoolFlag{Name: "offline", Usage: "static checks only: no network requests"},
		&cli.UintFlag{Name: "stable", Aliases: []string{"s"}, Usage: "flag pins committed within the last N days (too-fresh)", Category: "delay"},
		&cli.StringFlag{Name: "fail-on", Usage: "lowest severity that fails the run: error, warning or note", Value: core.SeverityError},
		&cli.BoolFlag{Name: "json", Usage: "write the report as JSON on stdout"},
		&cli.BoolFlag{Name: "sarif", Usage: "write the report as SARIF 2.1.0 on stdout (for code scanning upload)"},
		&cli.StringFlag{
			Name: "token", Aliases: []string{"t"}, Usage: "GitHub PAT token",
			Category: "authentication", EnvVars: []string{"GITHUB_TOKEN", "GITHUB_API"},
		},
		&cli.DurationFlag{Name: "timeout", Usage: "HTTP timeout for API calls (e.g. 30s, 2m)", Value: 30 * time.Second},
	},
	Action: func(c *cli.Context) error {
		failOn := c.String("fail-on")
		if core.SeverityRank(failOn) == 0 {
			return cli.Exit(fmt.Sprintf("--fail-on must be error, warning or note, not %q", failOn), 2)
		}
		if (c.Bool("json") || jsonReport != nil) && c.Bool("sarif") {
			return cli.Exit("--json and --sarif are exclusive", 2)
		}

		myFlags := core.NewFlags()
		myFlags.Report = jsonReport
		myFlags.Directory = c.String("directory")
		myFlags.File = c.String("file")
		myFlags.Exclude = c.String("exclude")
		myFlags.GitHubToken = c.String("token")
		myFlags.HTTPTimeout = c.Duration("timeout")
		if err := myFlags.InitializeCache(); err != nil {
			return cli.Exit(fmt.Sprintf("failed to initialize cache: %v", err), 2)
		}

		findings, err := myFlags.CheckPins(core.VerifyOptions{
			Online: !c.Bool("offline"),
			Stable: c.Uint("stable"),
		})
		if err != nil {
			return cli.Exit(err.Error(), 2)
		}

		if c.Bool("json") && jsonReport == nil {
			jsonReport = core.NewReport("check")
		}
		switch {
		case jsonReport != nil:
			jsonReport.AddFindings(findings...)
		case c.Bool("sarif"):
			err = core.WriteSARIF(os.Stdout, findings)
		default:
			err = core.WriteFindingsTable(os.Stdout, findings)
		}
		if err != nil {
			return cli.Exit(err.Error(), 2)
		}

		if core.FailsAt(findings, failOn) {
			return cli.Exit("", 1)
		}
		return nil
	},
}

var orgCmd = &cli.Command{
	Name:      "org",
	Usage:     "run ghat all across every non-fork repo for a GitHub/GitLab user, org or group",
	UsageText: "ghat org [--provider github|gitlab] [--owner name] [--limit 10] [--dry-run] [--pr] | [--check [--offline] [--fail-on error]]",
	Flags: []cli.Flag{
		pinOnlyFlag(),
		acceptMovedTagsFlag(),
		&cli.BoolFlag{
			Name:  "check",
			Usage: "run ghat check on every repo instead of pinning: report only, nothing is pushed or opened",
		},
		&cli.BoolFlag{
			Name:  "offline",
			Usage: "with --check: static checks only, no lookups",
		},
		&cli.StringFlag{
			Name:  "fail-on",
			Usage: "with --check: lowest severity that fails the run (error, warning or note)",
			Value: core.SeverityError,
		},
		&cli.StringFlag{
			Name:  "provider",
			Usage: "code host: github or gitlab",
			Value: "github",
		},
		&cli.StringFlag{
			Name:  "base-url",
			Usage: "self-hosted API root (e.g. https://gitlab.example.com)",
		},
		&cli.StringFlag{
			Name:    "owner",
			Aliases: []string{"o"},
			Usage:   "user, org, or GitLab group (default: authenticated user)",
		},
		&cli.StringSliceFlag{
			Name:    "repo",
			Aliases: []string{"r"},
			Usage:   "target a specific repo (owner/name); repeat for multiple; skips listing",
		},
		&cli.IntFlag{
			Name:  "offset",
			Usage: "skip the first N repos",
			Value: 0,
		},
		&cli.IntFlag{
			Name:  "limit",
			Usage: "stop after N repos (0 = all)",
			Value: 0,
		},
		&cli.BoolFlag{
			Name:    "dry-run",
			Aliases: []string{"dryrun"},
			Usage:   "show changes without writing or opening PRs",
		},
		&cli.BoolFlag{
			Name:  "pr",
			Usage: "open a pull request for each repo with changes",
		},
		&cli.BoolFlag{
			Name:  "auto-merge",
			Usage: "enable auto-merge on each PR (requires repo setting to be on)",
		},
		&cli.StringFlag{
			Name:     "token",
			Aliases:  []string{"t"},
			Usage:    "PAT for the chosen provider (default: $GITHUB_TOKEN or $GITLAB_TOKEN per --provider)",
			Category: "authentication",
		},
		&cli.StringFlag{
			Name:  "branch",
			Usage: "branch name for pinning PRs",
			Value: "ghat/pin-dependencies",
		},
		&cli.IntFlag{
			Name:  "rate-threshold",
			Usage: "pause when fewer than N API requests remain",
			Value: 200,
		},
		&cli.IntFlag{
			Name:  "parallelism",
			Usage: "number of repos to process concurrently (default 1 = sequential)",
			Value: 1,
		},
		&cli.DurationFlag{
			Name:  "timeout",
			Usage: "HTTP timeout for GitHub API calls (e.g. 30s, 2m)",
			Value: 30 * time.Second,
		},
		&cli.UintFlag{
			Name:  "stable",
			Usage: "use releases from N days ago (more stable)",
		},
	},
	Action: func(c *cli.Context) error {
		if t := c.Duration("timeout"); t > 0 {
			core.SetHTTPTimeout(t)
		}
		flags := &core.OrgFlags{
			Provider:    c.String("provider"),
			BaseURL:     c.String("base-url"),
			Owner:       c.String("owner"),
			Repos:       c.StringSlice("repo"),
			Token:       c.String("token"),
			Branch:      c.String("branch"),
			Offset:      c.Int("offset"),
			Limit:       c.Int("limit"),
			DryRun:      c.Bool("dry-run"),
			OpenPR:      c.Bool("pr"),
			AutoMerge:   c.Bool("auto-merge"),
			Threshold:   c.Int("rate-threshold"),
			Parallelism: c.Int("parallelism"),
			Stable:      c.Uint("stable"),
			PinOnly:     c.Bool("pin-only"),

			AcceptMovedTags: c.Bool("accept-moved-tags"),
			Check:           c.Bool("check"),
			Offline:         c.Bool("offline"),
		}
		failOn := c.String("fail-on")
		if flags.Check {
			if core.SeverityRank(failOn) == 0 {
				return cli.Exit(fmt.Sprintf("--fail-on must be error, warning or note, not %q", failOn), 2)
			}
			if flags.OpenPR || flags.AutoMerge {
				return cli.Exit("--check reports only; it cannot be combined with --pr or --auto-merge", 2)
			}
		}
		if flags.Token == "" {
			if strings.EqualFold(flags.Provider, "gitlab") {
				flags.Token = os.Getenv("GITLAB_TOKEN")
			} else {
				flags.Token = githubToken()
			}
		}
		flags.GitHubToken = githubToken()

		results, err := flags.RunBulk()
		if err != nil {
			return err
		}
		if flags.Check {
			return reportOrgCheck(results, failOn)
		}
		if jsonReport != nil {
			jsonReport.Repos = results
			moved := 0
			for _, r := range results {
				moved += len(r.MovedTags)
			}
			if moved > 0 {
				return fmt.Errorf("%d moved tag(s) kept at their existing pin; review, then rerun with --accept-moved-tags", moved)
			}
			return nil
		}

		var pinned, already, prOpen, errors, moved int
		for _, r := range results {
			switch r.Status {
			case "pinned":
				pinned++
				if r.PRUrl != "" {
					fmt.Printf("  PR  %s\n", r.PRUrl)
				}
			case "already-pinned":
				already++
			case "pr-open":
				prOpen++
				if r.PRUrl != "" {
					fmt.Printf("  PR  %s\n", r.PRUrl)
				}
			case "error":
				errors++
				fmt.Fprintf(os.Stderr, "  ERR %s: %v\n", r.Repo, r.Error)
			}
			for _, m := range r.MovedTags {
				moved++
				fmt.Fprintf(os.Stderr, "  MOVED %s: %s (kept existing pin)\n", r.Repo, m)
			}
			if len(r.Gaps) > 0 {
				for _, g := range r.Gaps {
					fmt.Fprintf(os.Stderr, "  GAP %s\n", g)
				}
			}
		}

		fmt.Printf("\n%d pinned, %d already clean, %d PR already open, %d errors\n",
			pinned, already, prOpen, errors)
		if moved > 0 {
			return fmt.Errorf("%d moved tag(s) kept at their existing pin; review, then rerun with --accept-moved-tags", moved)
		}
		return nil
	},
}

// reportOrgCheck prints (or adds to the --json report) the org --check
// results and fails when any repo has a finding at or above failOn, or any
// repo could not be checked.
func reportOrgCheck(results []core.RepoResult, failOn string) error {
	var clean, withFindings, failed int
	failing := false
	for _, r := range results {
		switch r.Status {
		case "clean":
			clean++
		case "findings":
			withFindings++
		case "error":
			failed++
		}
		if core.FailsAt(r.Findings, failOn) {
			failing = true
		}
	}

	if jsonReport != nil {
		jsonReport.Repos = results
	} else {
		for _, r := range results {
			switch r.Status {
			case "error":
				fmt.Printf("== %s: ERROR %v\n\n", r.Repo, r.Error)
			case "findings":
				fmt.Printf("== %s\n", r.Repo)
				_ = core.WriteFindingsTable(os.Stdout, r.Findings)
				fmt.Println()
			}
		}
		fmt.Printf("%d repo(s) clean, %d with findings, %d could not be checked\n", clean, withFindings, failed)
	}

	switch {
	case failing:
		return cli.Exit(fmt.Sprintf("findings at or above %s in %d repo(s)", failOn, withFindings), 1)
	case failed > 0:
		return cli.Exit(fmt.Sprintf("%d repo(s) could not be checked", failed), 2)
	}
	return nil
}

// githubToken returns the first non-empty value of GITHUB_TOKEN or GITHUB_API.
func githubToken() string {
	if t := os.Getenv("GITHUB_TOKEN"); t != "" {
		return t
	}
	return os.Getenv("GITHUB_API")
}

var lspCmd = &cli.Command{
	Name:      "lsp",
	Usage:     "start the ghat Language Server Protocol server (stdio)",
	UsageText: "ghat lsp [--token TOKEN]",
	Flags: []cli.Flag{
		&cli.StringFlag{
			Name:     "token",
			Aliases:  []string{"t"},
			Usage:    "GitHub PAT token for audit API calls",
			Category: "authentication",
			EnvVars:  []string{"GITHUB_TOKEN", "GITHUB_API"},
		},
		&cli.BoolFlag{
			Name:  "no-cache",
			Usage: "disable caching of API responses",
		},
		&cli.DurationFlag{
			Name:  "cache-ttl",
			Usage: "cache time-to-live (e.g., 24h, 1h30m)",
			Value: 24 * time.Hour,
		},
		&cli.BoolFlag{
			Name:  "stdio",
			Usage: "use stdio transport (default, added automatically by vscode-languageclient)",
		},
	},
	Action: func(c *cli.Context) error {
		token := c.String("token")
		if token == "" {
			token = githubToken()
		}
		cache, err := core.NewCache(c.Duration("cache-ttl"), !c.Bool("no-cache"))
		if err != nil {
			log.Warn().Err(err).Msg("cache init failed, running without cache")
			cache, _ = core.NewCache(0, false)
		}
		if err := lsp.New(token, cache).Run(); err != nil {
			// Write to stderr directly — log.Fatal calls os.Exit(1) even with Nop logger.
			fmt.Fprintf(os.Stderr, "ghat-lsp: %v\n", err)
		}
		return nil
	},
}

// argsExempt lists commands allowed to receive positional arguments. lsp is
// launched by editor clients that may append their own arguments.
var argsExempt = map[string]bool{"lsp": true}

// rejectPositionalArgs wraps every command's Action so a stray positional
// argument is an error. No ghat command takes positional arguments, and
// urfave/cli stops parsing flags at the first one, so a value given to a bool
// flag (e.g. "--continue-on-error true") would otherwise silently drop every
// flag after it.
func rejectPositionalArgs(cmds []*cli.Command) {
	for _, cmd := range cmds {
		rejectPositionalArgs(cmd.Subcommands)
		if cmd.Action == nil || argsExempt[cmd.Name] {
			continue
		}
		action := cmd.Action
		cmd.Action = func(c *cli.Context) error {
			if c.NArg() > 0 {
				return fmt.Errorf("%s: unexpected argument(s) %q; flags after the first one were not parsed (bool flags take no value: use --flag or --flag=false)",
					c.Command.FullName(), c.Args().Slice())
			}
			return action(c)
		}
	}
}

func formatBytes(bytes int64) string {
	const unit = 1024
	if bytes < unit {
		return fmt.Sprintf("%d B", bytes)
	}
	div, exp := int64(unit), 0
	for n := bytes / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(bytes)/float64(div), "KMGTPE"[exp])
}
