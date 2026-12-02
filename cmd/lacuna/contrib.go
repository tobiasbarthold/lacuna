package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/contrib"
	"github.com/tobiasbarthold/lacuna/internal/httpx"
	"github.com/tobiasbarthold/lacuna/internal/paths"
	"github.com/tobiasbarthold/lacuna/internal/store"
)

func init() {
	register("contrib", "community contributions: check an issue event, import contrib/, collect reaction votes", runContrib)
	register("login", "log in to GitHub (device flow) to contribute and vote from the app", runLogin)
	register("logout", "forget the stored GitHub token", runLogout)
}

func runContrib(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "Usage: lacuna contrib check|import|votes [flags]  (-h for flags)")
		return errUsage
	}
	sub, args := args[0], args[1:]
	fs := newFlagSet("contrib "+sub, stderr, "[flags]")
	dataDir := fs.String("data-dir", "", "data directory (default ~/.lacuna; respects $LACUNA_DATA_DIR, $XDG_DATA_HOME, %APPDATA%)")
	dbPath := fs.String("db", "", "database file (default <data-dir>/data/lacuna.db)")
	dir := fs.String("dir", "contrib", "contributions directory (contrib/ of the repo)")
	var event, out, issuesJSON, repo *string
	var issueN *int
	switch sub {
	case "check":
		event = fs.String("event", "", "issues webhook payload (JSON; offline check, never approved)")
		issueN = fs.Int("issue", 0, "read issue N and its review state (approved label, edits) from the GitHub API with $GITHUB_TOKEN")
		repo = fs.String("repo", contrib.DefaultRepo, "repository of --issue")
		out = fs.String("out", "", "write the result JSON here (default stdout)")
	case "import":
	case "votes":
		issuesJSON = fs.String("issues", "", "read issues (with reactions) from this JSON file instead of the GitHub API")
		repo = fs.String("repo", contrib.DefaultRepo, "repository whose issues carry the votes")
	default:
		fmt.Fprintln(stderr, "Usage: lacuna contrib check|import|votes [flags]")
		return errUsage
	}
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	d, err := paths.DataDir(*dataDir)
	if err != nil {
		return err
	}
	if *dbPath == "" {
		*dbPath = paths.SnapshotDB(d)
	}
	st, err := store.Open(ctx, *dbPath)
	if err != nil {
		return err
	}
	defer st.Close()
	switch sub {
	case "check":
		var ev contrib.Event
		var rv contrib.Review
		switch {
		case *issueN > 0:
			// The issue, its labels and the approval are read in one consistent API query at check
			// time (never from the event payload), so a late run cannot approve newer text.
			rc := &contrib.ReviewClient{HTTP: httpx.New(httpx.Options{Logf: log.New(stderr, "", log.LstdFlags).Printf}),
				Repo: *repo, Token: os.Getenv("GITHUB_TOKEN")}
			if ev.Issue, rv, err = rc.Fetch(ctx, *issueN); err != nil {
				return err
			}
			ev.Action = "opened"
			if ev.Issue.State == "closed" {
				ev.Action = "closed"
			}
			fmt.Fprintf(stderr, "issue #%d: approved=%t by=%q reason=%q recent=%d trusted=%t\n", *issueN, rv.Approved, rv.By, rv.Reason, rv.RecentIssues, rv.AuthorTrusted)
		case *event != "":
			b, err := os.ReadFile(*event)
			if err != nil {
				return fmt.Errorf("event: %w", err)
			}
			if err := json.Unmarshal(b, &ev); err != nil {
				return fmt.Errorf("event: %w", err)
			}
		default:
			return fmt.Errorf("contrib check: need --issue N (GitHub API) or --event FILE")
		}
		res, err := contrib.Check(ctx, contrib.StoreCatalog{St: st}, ev, *dir, rv)
		if err != nil {
			return err
		}
		js, _ := json.MarshalIndent(res, "", "  ")
		if *out != "" {
			return os.WriteFile(*out, append(js, '\n'), 0o644)
		}
		_, err = fmt.Fprintln(stdout, string(js))
		return err
	case "import":
		cs, err := contrib.Load(*dir)
		if err != nil {
			return err
		}
		stats, err := contrib.Import(ctx, st, cs, time.Now().UTC())
		if err != nil {
			return err
		}
		js, _ := json.Marshal(stats)
		fmt.Fprintf(stdout, "imported %d contributions from %s: %s\n", len(cs), *dir, js)
		return nil
	default: // votes
		cs, err := contrib.Load(*dir)
		if err != nil {
			return err
		}
		var issues []contrib.Issue
		if *issuesJSON != "" {
			b, err := os.ReadFile(*issuesJSON)
			if err != nil {
				return err
			}
			if err := json.Unmarshal(b, &issues); err != nil {
				return fmt.Errorf("%s: %w", *issuesJSON, err)
			}
		} else {
			client := httpx.New(httpx.Options{Logf: log.New(stderr, "", log.LstdFlags).Printf})
			if issues, err = contrib.FetchIssues(ctx, client, "", *repo, contrib.LabelContribution, os.Getenv("GITHUB_TOKEN")); err != nil {
				return err
			}
		}
		stats, err := contrib.ApplyVotes(ctx, st, cs, issues, time.Now().UTC())
		if err != nil {
			return err
		}
		fmt.Fprintf(stdout, "votes: %d issues listed, %d with reactions, targets %v\n", len(issues), stats.Issues, stats.Targets)
		return nil
	}
}

func runLogin(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := newFlagSet("login", stderr, "[flags]")
	dataDir := fs.String("data-dir", "", "data directory (default ~/.lacuna; respects $LACUNA_DATA_DIR, $XDG_DATA_HOME, %APPDATA%)")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	d, err := paths.DataDir(*dataDir)
	if err != nil {
		return err
	}
	client := httpx.New(httpx.Options{})
	flow := &contrib.DeviceFlow{HTTP: client}
	dc, err := flow.Start(ctx)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Open %s and enter the code %s (valid %d min).\nWaiting for GitHub …\n", dc.VerificationURI, dc.UserCode, dc.ExpiresIn/60)
	tok, err := flow.Poll(ctx, dc)
	if err != nil {
		return err
	}
	gh := &contrib.GitHub{HTTP: client, Token: tok.AccessToken}
	if tok.Login, err = gh.User(ctx); err != nil {
		fmt.Fprintf(stderr, "warning: could not read the GitHub user: %v\n", err)
	}
	if err := contrib.SaveToken(d, tok); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Logged in as %s (scope %s). Token stored in %s (mode 0600).\n", tok.Login, tok.Scope, contrib.TokenPath(d))
	return nil
}

func runLogout(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := newFlagSet("logout", stderr, "[flags]")
	dataDir := fs.String("data-dir", "", "data directory (default ~/.lacuna; respects $LACUNA_DATA_DIR, $XDG_DATA_HOME, %APPDATA%)")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	d, err := paths.DataDir(*dataDir)
	if err != nil {
		return err
	}
	if err := contrib.DeleteToken(d); err != nil {
		return err
	}
	fmt.Fprintln(stdout, "Logged out (token removed). To revoke the app's access entirely: https://github.com/settings/applications")
	return nil
}
