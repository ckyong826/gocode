package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime/debug"

	"github.com/ckyong826/gocode/internal/client"
	"github.com/ckyong826/gocode/internal/update"
)

// Set only by the build command. Source builds are explicitly development builds.
var releaseVersion = "dev"

func versionText(version string, info *debug.BuildInfo) string {
	revision, dirty := "unknown", false
	if info != nil {
		for _, setting := range info.Settings {
			switch setting.Key {
			case "vcs.revision":
				if setting.Value != "" {
					revision = setting.Value
				}
			case "vcs.modified":
				dirty = setting.Value == "true"
			}
		}
	}
	if dirty {
		revision += ", dirty"
	}
	return fmt.Sprintf("gocode %s (commit %s)", version, revision)
}

func run(ctx context.Context, args []string, out, diagnostics io.Writer) int {
	if len(args) == 1 && args[0] == "--version" {
		info, _ := debug.ReadBuildInfo()
		if _, err := fmt.Fprintln(out, versionText(releaseVersion, info)); err != nil {
			return 1
		}
		return 0
	}
	if len(args) > 0 && args[0] == "update" {
		if len(args) != 1 {
			fmt.Fprintln(diagnostics, "Usage: gocode update")
			return 2
		}
		if err := update.Update(ctx, releaseVersion, out, diagnostics); err != nil {
			fmt.Fprintln(diagnostics, "gocode update:", err)
			return 1
		}
		return 0
	}
	return client.RunCLIWithStartupCheck(ctx, args, out, diagnostics, func(ctx context.Context, home string) string {
		return update.Notice(ctx, releaseVersion, home)
	})
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}
