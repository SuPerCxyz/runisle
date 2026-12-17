package runtime

import (
	"fmt"
	"strings"
)

// MaxLegacyAgentDigests bounds the explicit compatibility digests supplied by
// the deployment. Legacy agents are never trusted implicitly.
const MaxLegacyAgentDigests = 16

// ParseLegacyAgentDigests parses a comma-separated environment value of
// lowercase SHA-256 hex digests. Empty input means no legacy digests.
func ParseLegacyAgentDigests(name, raw string) ([]string, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var digests []string
	seen := make(map[string]bool)
	for _, item := range strings.Split(raw, ",") {
		digest := strings.TrimSpace(item)
		if !nativeDigest.MatchString(digest) {
			return nil, fmt.Errorf("%s must contain comma-separated 64-character lowercase hexadecimal SHA-256 digests", name)
		}
		if seen[digest] {
			continue
		}
		seen[digest] = true
		digests = append(digests, digest)
		if len(digests) > MaxLegacyAgentDigests {
			return nil, fmt.Errorf("%s accepts at most %d distinct digests", name, MaxLegacyAgentDigests)
		}
	}
	return digests, nil
}
