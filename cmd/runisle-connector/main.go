package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"time"

	"runisle/internal/connector"
	"runisle/internal/platform"
)

type prefixes []string

func (p *prefixes) String() string { return fmt.Sprint([]string(*p)) }

func (p *prefixes) Set(path string) error {
	*p = append(*p, path)
	return nil
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	if err := run(ctx, os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, out, stderr io.Writer) error {
	const usage = "Usage: runisle-connector inspect|sync|git-archive|git-restore|git-stage|git-fetch|register|resolve|sync-local|open --root <authorized-directory> [options]"
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		_, err := fmt.Fprintln(out, usage)
		return err
	}
	action := args[0]
	switch action {
	case "inspect", "sync", "git-archive", "git-restore", "git-stage", "git-fetch", "register", "resolve", "sync-local", "open":
	default:
		return errors.New(usage)
	}
	flags := flag.NewFlagSet(action, flag.ContinueOnError)
	flags.SetOutput(stderr)
	root := flags.String("root", "", "explicitly authorized local directory")
	var include, exclude prefixes
	flags.Var(&include, "include", "include a relative path prefix from cache or Git ignore rules (repeatable)")
	flags.Var(&exclude, "exclude", "exclude a relative path prefix (repeatable)")
	var input connector.DirectorySync
	var gitInput connector.GitUpload
	var project, revision, repository string
	var grant connector.LocalAccess
	var task, commandKey, checkpoint string
	trusted := action == "register" || action == "sync-local" || action == "resolve" || action == "open"
	if trusted {
		flags.SetOutput(io.Discard)
		flags.StringVar(&grant.AuthorizedRoot, "authorized-root", "", "approved absolute parent directory")
		flags.StringVar(&grant.State, "state-dir", "", "private 0700 directory outside the authorized root")
		if action != "resolve" {
			flags.StringVar(&revision, "base", "", "last synchronized project revision")
		}
		if action == "open" {
			flags.StringVar(&task, "task", "build", "environment task kind")
			flags.StringVar(&commandKey, "request-id", "", "stable idempotency key for this opening")
			flags.StringVar(&checkpoint, "checkpoint", "", "authorized checkpoint instead of --base")
		}
		if action == "register" {
			flags.StringVar(&project, "project", "", "current project ID")
			flags.StringVar(&repository, "source", "", "published directory or repository ID")
		}
	}
	var endpoint, destination *string
	if action == "git-archive" || action == "git-restore" || action == "git-fetch" {
		destination = flags.String("output", "", "new private destination directory")
	}
	if trusted || action == "sync" || action == "git-stage" || action == "git-fetch" {
		origin := os.Getenv("RUNISLE_CONNECTOR_API_URL")
		if origin == "" {
			origin = "http://127.0.0.1:8080"
		}
		endpoint = flags.String("api-url", origin, "RunIsle API origin")
	}
	switch action {
	case "git-stage":
		flags.StringVar(&gitInput.ProjectID, "project", "", "authorized Git or mixed project ID")
		flags.StringVar(&gitInput.ConnectorID, "connector", "", "stable local connector ID")
		flags.StringVar(&gitInput.RepositoryRef, "repository", "", "stable opaque local repository ID")
		flags.StringVar(&gitInput.BaseRevision, "base", "", "last authorized project revision")
		flags.StringVar(&gitInput.MountPath, "mount", ".", "relative project mount")
	case "git-fetch":
		flags.StringVar(&project, "project", "", "authorized project ID")
		flags.StringVar(&revision, "base", "", "fixed project revision to restore")
		flags.StringVar(&repository, "repository", "", "published project repository ID")
	case "sync":
		flags.StringVar(&input.ProjectID, "project", "", "authorized RunIsle project ID")
		flags.StringVar(&input.SourceID, "source", "", "existing directory source ID to update")
		flags.StringVar(&input.BaseRevisionID, "base", "", "last synchronized project revision (required with --source)")
		flags.StringVar(&input.Name, "name", "", "display name of a new source")
		flags.StringVar(&input.MountPath, "mount", "", "relative project mount (default . for a new source)")
	}
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		if trusted {
			return errors.New(usage)
		}
		return err
	}
	if flags.NArg() != 0 {
		return errors.New(usage)
	}
	policy, err := connector.NewPolicy(include, exclude)
	if err != nil {
		if trusted {
			return errors.New("use relative paths for Connector include and exclude rules")
		}
		return err
	}
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	if action == "inspect" {
		snapshot, err := connector.Inspect(ctx, *root, policy)
		if err != nil {
			return err
		}
		return encoder.Encode(snapshot)
	}
	if action == "git-archive" || action == "git-restore" {
		var err error
		if action == "git-archive" {
			err = connector.ArchiveGit(ctx, *root, *destination, policy)
		} else {
			err = connector.RestoreGit(ctx, *root, *destination, policy)
		}
		if err != nil {
			return err
		}
		return encoder.Encode(map[string]string{"destination": *destination})
	}
	key := os.Getenv("RUNISLE_CONNECTOR_API_KEY")
	client, err := connector.NewClient(*endpoint, key)
	if err != nil {
		return err
	}
	if trusted {
		grant.Root, grant.Policy = *root, policy
		switch action {
		case "register":
			res, err := client.RegisterLocal(ctx, grant, project, repository, revision)
			if err != nil {
				return err
			}
			return encoder.Encode(res)
		case "resolve":
			res, err := client.ResolveLocal(ctx, grant)
			if err != nil {
				return err
			}
			return encoder.Encode(struct {
				platform.ProjectResolution
				RemoteCheck string `json:"remote_check_status"`
			}{res, "not_checked"})
		case "sync-local":
			res, err := client.SyncLocal(ctx, grant, revision)
			if err != nil {
				return connector.SafeSyncError(err)
			}
			return encoder.Encode(map[string]any{"project_id": res.ProjectID, "project_revision_manifest_id": res.ID, "source_id": res.SourceID, "uploaded_bytes": res.UploadedBytes, "changed_files": res.ChangedFiles, "unchanged": res.Unchanged})
		case "open":
			if !platform.ValidID(commandKey) || !platform.ValidID(task) || (revision == "") == (checkpoint == "") {
				return errors.New("supply --request-id, --task and either --base or --checkpoint")
			}
			intent, _ := json.Marshal(map[string]any{"task_kind": task, "scope": map[string]string{"kind": "project"}, "role": "workspace"})
			open := platform.SessionOpen{Mode: "new_from_saved_revision", Baseline: platform.SessionBaseline{ProjectRevision: revision, CheckpointID: checkpoint}, EnvironmentContext: intent, EnvironmentRequest: json.RawMessage(`{"mode":"auto"}`)}
			res, err := client.OpenLocal(ctx, grant, open, commandKey)
			if err != nil {
				return err
			}
			return encoder.Encode(struct {
				platform.SessionOpening
				RemoteCheck string `json:"remote_check_status"`
			}{res, "not_checked"})
		}
	}
	if action == "git-stage" {
		gitInput.ArchiveDir = *root
		staged, err := client.StageGitArchive(ctx, gitInput)
		if err != nil {
			return err
		}
		return encoder.Encode(staged)
	}
	if action == "git-fetch" {
		if err := client.RestorePublishedGit(ctx, project, revision, repository, *destination, policy); err != nil {
			return err
		}
		return encoder.Encode(map[string]string{"destination": *destination})
	}
	input.Root, input.Policy = *root, policy
	result, err := client.SyncDirectory(ctx, input)
	if err != nil {
		return err
	}
	return encoder.Encode(result)
}
