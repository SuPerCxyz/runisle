package platform

import "testing"

func TestGuestWriteIdempotencyTagScope(t *testing.T) {
	base := guestWriteIdempotencyTag("tenant", "user", "", "sandbox", "incarnation", "sandbox.file.upload", "request-key")
	if base == "" {
		t.Fatal("empty Guest write tag")
	}
	if otherKey := guestWriteIdempotencyTag("tenant", "user", "key-one", "sandbox", "incarnation", "sandbox.file.upload", "request-key"); otherKey == base {
		t.Fatal("key-bound ordinary write shared the owner-scoped saved-file tag")
	}
	if otherKey := guestWriteIdempotencyTag("tenant", "user", "key-two", "sandbox", "incarnation", "sandbox.file.upload", "request-key"); otherKey == guestWriteIdempotencyTag("tenant", "user", "key-one", "sandbox", "incarnation", "sandbox.file.upload", "request-key") {
		t.Fatal("different issuing keys shared a key-bound tag")
	}
	if again := guestWriteIdempotencyTag("tenant", "user", "", "sandbox", "incarnation", "sandbox.file.upload", "request-key"); again != base {
		t.Fatal("owner-scoped saved-file tag changed between keys")
	}
}
