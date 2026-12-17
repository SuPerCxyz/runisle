package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"runisle/internal/platform"
)

func prepareGitPackUpload(ctx context.Context, root *os.Root, input platform.GitConnectorUpload) ([]byte, map[string]chunkLocation, error) {
	const packPath = "objects.pack"
	info, err := root.Lstat(packPath)
	if err != nil || info.Size() != input.Archive.PackSize || info.Size() > maxPackBytes {
		return nil, nil, errors.New("the local Git pack size does not match its manifest")
	}
	file, err := openRegular(root, packPath, info)
	if err != nil {
		return nil, nil, err
	}
	boundaries, err := platform.GitPackBoundaries(ctx, file, input.Archive)
	if closeErr := file.Close(); err != nil || closeErr != nil {
		return nil, nil, fmt.Errorf("verify the local Git pack: %w", errors.Join(err, closeErr))
	}
	if gitPackChunkCount(boundaries) > maxChunks {
		boundaries = nil
	}
	buffer := make([]byte, platform.MaxObjectSize)
	for {
		input.Pack = platform.File{Path: packPath, Mode: 0600}
		locations := make(map[string]chunkLocation)
		if _, err := scanFile(ctx, root, info, &input.Pack, locations, buffer, nil, boundaries, false); err != nil {
			return nil, nil, err
		}
		if input.Pack.SHA256 != input.Archive.PackDigest {
			return nil, nil, errors.New("the local Git pack digest does not match its manifest")
		}
		body, err := json.Marshal(input)
		if err != nil {
			return nil, nil, err
		}
		if len(body) <= maxSyncRequest {
			return body, locations, nil
		}
		if len(boundaries) == 0 {
			return nil, nil, errors.New("the Git archive manifest exceeds RunIsle's 1 MiB request limit")
		}
		boundaries = nil
	}
}

func gitPackChunkCount(boundaries []int64) int {
	var start int64
	count := 0
	for _, end := range boundaries {
		count += int((end - start + platform.MaxObjectSize - 1) / platform.MaxObjectSize)
		start = end
	}
	return count
}
