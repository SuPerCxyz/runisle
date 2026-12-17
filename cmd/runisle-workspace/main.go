package main

import (
	"archive/tar"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"syscall"
	"time"

	"runisle/internal/guestarchive"
	"runisle/internal/guestpty"
)

func main() {
	log.SetFlags(0)
	if len(os.Args) > 1 && os.Args[1] == guestpty.SupervisorMode {
		os.Exit(supervise(os.Args[2:]))
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := run(ctx, os.Args[1:], os.Stdin, os.Stdout); err != nil {
		log.Fatal("workspace transfer failed: ", err)
	}
}

func run(ctx context.Context, args []string, stdin io.Reader, stdout io.Writer) error {
	if len(args) < 2 || len(args) > 3 || os.Geteuid() == 0 {
		return errors.New("usage as an unprivileged Guest user: runisle-workspace {import|export|read-safe|write-safe|directory|clean} STAGED_FILE [REQUEST_FILE]")
	}
	if args[0] == "clean" && len(args) == 2 {
		if !safeStageName(args[1]) {
			return errors.New("invalid staging path")
		}
		if err := syscall.Unlink(args[1]); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	if len(args) == 3 {
		if !safeStageName(args[1]) || !safeStageName(args[2]) || args[1] == args[2] {
			return errors.New("invalid staging path")
		}
		file, err := readStageFile(args[2], 2<<20)
		if err != nil {
			return err
		}
		defer file.Close()
		stdin = file
	} else if args[0] != "import" && args[0] != "export" {
		return errors.New("a staged request is required")
	}
	root, err := os.OpenRoot("/workspace")
	if err != nil {
		return err
	}
	defer root.Close()
	request := json.NewDecoder(io.LimitReader(stdin, 2<<20))
	request.DisallowUnknownFields()
	var receipt guestarchive.Receipt
	switch args[0] {
	case "directory":
		return directory(ctx, root, request, stdout)
	case "read", "write", "read-safe", "write-safe":
		return transferFile(ctx, root, args[0], args[1], request, stdout)
	case "import":
		if err := request.Decode(&receipt); err != nil || !receipt.Valid() {
			return errors.New("invalid workspace receipt")
		}
		input, err := readStageFile(args[1], receipt.Size)
		if err != nil {
			return err
		}
		defer input.Close()
		info, err := input.Stat()
		if err != nil || !info.Mode().IsRegular() || info.Size() != receipt.Size {
			return errors.New("workspace archive file differs from its receipt")
		}
		if err := guestarchive.Import(ctx, root, receipt, input, -1, -1); errors.Is(err, guestarchive.ErrBusy) {
			if err := verifyImportReplay(ctx, root, receipt, input); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
	case "export":
		var selection struct {
			Binding    guestarchive.Binding              `json:"binding"`
			Paths      []string                          `json:"paths"`
			Checkpoint *guestarchive.CheckpointSelection `json:"checkpoint,omitempty"`
		}
		if err := request.Decode(&selection); err != nil || !selection.Binding.Valid() || selection.Checkpoint != nil && len(selection.Paths) != 0 {
			return errors.New("invalid workspace selection")
		}
		output, err := os.OpenFile(args[1], os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0600)
		if err != nil {
			return err
		}
		if selection.Checkpoint == nil {
			receipt, err = guestarchive.Export(ctx, root, selection.Binding, selection.Paths, output)
		} else {
			receipt, err = guestarchive.ExportCheckpoint(ctx, root, selection.Binding, *selection.Checkpoint, output)
		}
		if err := errors.Join(err, output.Close()); err != nil {
			return errors.Join(err, os.Remove(args[1]))
		}
	default:
		return errors.New("invalid workspace operation")
	}
	if err := json.NewEncoder(stdout).Encode(receipt); err != nil {
		return fmt.Errorf("write transfer receipt: %w", err)
	}
	return nil
}

var stageName = regexp.MustCompile(`^runisle-(checkpoint|file)-[A-Z2-7]{26}\.(data|json|tar)$`)

func safeStageName(name string) bool {
	return filepath.Dir(name) == "/tmp" && filepath.Clean(name) == name && stageName.MatchString(filepath.Base(name))
}

func readStageFile(name string, limit int64) (*os.File, error) {
	input, err := os.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	info, err := input.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Sys().(*syscall.Stat_t).Nlink != 1 || info.Size() > limit {
		input.Close()
		return nil, errors.New("invalid staged data file")
	}
	return input, nil
}

func verifyImportReplay(ctx context.Context, root *os.Root, receipt guestarchive.Receipt, input *os.File) error {
	if _, err := input.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if err := guestarchive.Verify(ctx, receipt, input); err != nil {
		return err
	}
	paths := make([]string, 0)
	archive := tar.NewReader(io.NewSectionReader(input, 0, receipt.Size))
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		entry, err := archive.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil || len(paths) >= 10000 {
			return guestarchive.ErrInvalid
		}
		paths = append(paths, entry.Name)
	}
	observed, err := guestarchive.Export(ctx, root, receipt.Binding, paths, io.Discard)
	if err != nil || observed != receipt {
		return guestarchive.ErrBusy
	}
	return nil
}
