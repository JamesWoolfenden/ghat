package main

import (
	"strings"
	"testing"

	"github.com/jameswoolfenden/ghat/src/core"
	"github.com/urfave/cli/v2"
)

func newGuardedApp(ran *bool) *cli.App {
	app := &cli.App{
		Commands: []*cli.Command{
			{
				Name: "swot",
				Flags: []cli.Flag{
					&cli.BoolFlag{Name: "continue-on-error"},
					&cli.StringFlag{Name: "exclude"},
				},
				Action: func(*cli.Context) error { *ran = true; return nil },
			},
			{
				Name:   "lsp",
				Action: func(*cli.Context) error { *ran = true; return nil },
			},
			{
				Name: "cache",
				Subcommands: []*cli.Command{
					{Name: "clear", Action: func(*cli.Context) error { *ran = true; return nil }},
				},
			},
		},
	}
	rejectPositionalArgs(app.Commands)
	return app
}

func TestRejectPositionalArgs(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		wantErr string
	}{
		{"flags only", []string{"ghat", "swot", "--continue-on-error", "--exclude", "/example/"}, ""},
		{"bool flag given a value", []string{"ghat", "swot", "--continue-on-error", "true", "--exclude", "/example/"}, `unexpected argument(s) ["true" "--exclude" "/example/"]`},
		{"bool flag explicit form", []string{"ghat", "swot", "--continue-on-error=false"}, ""},
		{"subcommand stray arg", []string{"ghat", "cache", "clear", "oops"}, "unexpected argument(s)"},
		{"lsp is exempt", []string{"ghat", "lsp", "extra"}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ran := false
			err := newGuardedApp(&ran).Run(tt.args)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if !ran {
					t.Fatal("action did not run")
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error = %v, want containing %q", err, tt.wantErr)
			}
			if ran {
				t.Fatal("action ran despite stray arguments")
			}
		})
	}
}

func TestApplyStableOnlyWhenGiven(t *testing.T) {
	run := func(args ...string) *core.Flags {
		f := core.NewFlags()
		app := &cli.App{Commands: []*cli.Command{{
			Name:   "pin",
			Flags:  []cli.Flag{stableFlag()},
			Action: func(c *cli.Context) error { applyStable(c, f); return nil },
		}}}
		if err := app.Run(append([]string{"ghat", "pin"}, args...)); err != nil {
			t.Fatal(err)
		}
		return f
	}

	if f := run(); f.Days != nil {
		t.Fatalf("no --stable must leave the cooldown off, got %d", *f.Days)
	}
	if f := run("--stable", "30"); f.Days == nil || *f.Days != 30 {
		t.Fatalf("--stable 30: got %v", f.Days)
	}
	if f := run("-s", "7"); f.Days == nil || *f.Days != 7 {
		t.Fatalf("-s 7: got %v", f.Days)
	}
	if f := run("--stable", "0"); f.Days == nil || *f.Days != 0 {
		t.Fatalf("an explicit --stable 0 is set, not absent: got %v", f.Days)
	}
}

func TestPinnerCommandsAcceptStable(t *testing.T) {
	for _, cmd := range []*cli.Command{shakeCmd, kubeCmd, dockCmd, subCmd} {
		found := false
		for _, fl := range cmd.Flags {
			if fl.Names()[0] == "stable" {
				found = true
			}
		}
		if !found {
			t.Errorf("%s has no --stable flag", cmd.Name)
		}
	}
}

func TestImageCommandsAcceptPinOnly(t *testing.T) {
	for _, cmd := range []*cli.Command{kubeCmd, dockCmd, orgCmd} {
		found := false
		for _, fl := range cmd.Flags {
			if fl.Names()[0] == "pin-only" {
				found = true
			}
		}
		if !found {
			t.Errorf("%s has no --pin-only flag, so image tags would always move", cmd.Name)
		}
	}
}
