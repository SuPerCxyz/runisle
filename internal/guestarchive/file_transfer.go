package guestarchive

const (
	MaxGuestFileBytes       = 1 << 20
	MaxArtifactFileBytes    = 8 << 20
	MaxSandboxArtifactBytes = int64(10) << 30
	ArtifactRangeChunk      = int64(8 << 20)
)

type FileRequest struct {
	Path           string  `json:"path"`
	Offset         int     `json:"offset,omitempty"`
	Limit          int     `json:"limit,omitempty"`
	Tag            string  `json:"tag,omitempty"`
	ExpectSHA256   *string `json:"expected_sha256"`
	Size           int64   `json:"size,omitempty"`
	TransferSHA256 string  `json:"transfer_sha256,omitempty"`
}

type FileReceipt struct {
	Path           string `json:"path"`
	SHA256         string `json:"sha256"`
	Size           int64  `json:"size"`
	TransferSHA256 string `json:"transfer_sha256"`
	TransferSize   int64  `json:"transfer_size"`
	Truncated      bool   `json:"truncated"`
}

// ArtifactRangeRequest is only accepted by a Guest Agent that advertises
// LargeArtifacts in Ready. Limit=0 is a metadata-only stat request.
type ArtifactRangeRequest struct {
	Path    string `json:"path"`
	Offset  int64  `json:"offset"`
	Limit   int64  `json:"limit"`
	Version string `json:"version,omitempty"`
}

type ArtifactFileInfo struct {
	Path    string `json:"path"`
	Size    int64  `json:"size"`
	Version string `json:"version"`
}

type ArtifactRangeReceipt struct {
	Path    string `json:"path"`
	Size    int64  `json:"size"`
	Version string `json:"version"`
	Offset  int64  `json:"offset"`
	Length  int64  `json:"length"`
}

func (q ArtifactRangeRequest) Valid() bool {
	if !ValidGuestFilePath(q.Path) || q.Offset < 0 {
		return false
	}
	if q.Limit == 0 {
		return q.Offset == 0 && q.Version == ""
	}
	return q.Limit > 0 && q.Limit <= ArtifactRangeChunk && ValidDigest(q.Version)
}

func ValidGuestFilePath(name string) bool {
	return name != "." && DirectoryPath(name)
}

func ValidDigest(value string) bool { return digest.MatchString(value) }
