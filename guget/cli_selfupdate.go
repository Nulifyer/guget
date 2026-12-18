package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/nulifyer/guget/internal/selfupdate"
)

// runSelfUpdate parses argv itself so tests can inject the updater.
func (r *cliRuntime) runSelfUpdate(ctx context.Context, argv []string, updater *selfupdate.Updater, executable func() (string, error)) ExitCode {
	spec := lookupCLIVerb("self-update")
	if wantsHelp(argv) {
		fmt.Fprint(r.stdout, verbHelp(spec))
		return ExitSuccess
	}
	inv, err := r.prepareInvocation(spec, argv)
	if err != nil {
		return r.usageError(spec, err)
	}
	return r.runSelfUpdateWith(ctx, inv, updater, executable)
}

func (r *cliRuntime) runSelfUpdateWith(ctx context.Context, inv *cliInvocation, updater *selfupdate.Updater, executable func() (string, error)) ExitCode {
	args := inv.args
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	prerelease := args.bools["prerelease"] || updater.OnPrereleaseTrack()
	release, err := updater.Newest(ctx, prerelease)
	if err != nil {
		fmt.Fprintf(r.stderr, "guget: %v\n", err)
		if errors.Is(err, selfupdate.ErrDevelopment) {
			return ExitRefused
		}
		return ExitSource
	}
	if !release.Available {
		if prerelease {
			fmt.Fprintln(r.stdout, "Guget is already current; no newer release is available.")
		} else {
			fmt.Fprintln(r.stdout, "Guget is already current; no newer stable release is available.")
		}
		return ExitSuccess
	}
	if args.bools["check"] {
		command := "guget self-update"
		if prerelease && !updater.OnPrereleaseTrack() {
			command += " --prerelease"
		}
		fmt.Fprintf(r.stdout, "guget %s available; run %s to install.\n", release.Version, command)
		return ExitSuccess
	}
	path, err := executable()
	if err == nil {
		err = updater.Install(ctx, release, path)
	}
	if err != nil {
		fmt.Fprintf(r.stderr, "guget: self-update failed: %v\n", err)
		return ExitWrite
	}
	fmt.Fprintf(r.stdout, "Updated guget to %s.\n", release.Version)
	r.refreshSkill(ctx, updater, release)
	return ExitSuccess
}

// refreshSkill brings existing copies of the guget agent skill up to the
// installed release. The binary is already replaced, so a failure here is a
// warning, not a failed update.
func (r *cliRuntime) refreshSkill(ctx context.Context, updater *selfupdate.Updater, release selfupdate.Release) {
	home, err := os.UserHomeDir()
	if err != nil {
		return
	}
	updated, err := updater.RefreshSkill(ctx, release, home)
	for _, dir := range updated {
		fmt.Fprintf(r.stdout, "Updated the guget agent skill in %s.\n", dir)
	}
	if err != nil {
		fmt.Fprintf(r.stderr, "Warning: %v\n", err)
	}
}
