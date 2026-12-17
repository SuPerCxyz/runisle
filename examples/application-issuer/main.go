// This offline example creates synthetic files for an isolated demo tenant.
// The Ed25519 signing key exists only in this process.
package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"runisle/internal/platform"
)

func writeNew(dir, name string, value any) bool {
	f, err := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
	if err != nil {
		return false
	}
	written := json.NewEncoder(f).Encode(value) == nil
	return f.Close() == nil && written
}

func main() {
	suite := len(os.Args) == 3 && os.Args[2] == "suite"
	if (len(os.Args) != 2 && !suite) || !filepath.IsAbs(os.Args[1]) || os.Mkdir(os.Args[1], 0700) != nil {
		fmt.Fprintln(os.Stderr, "Provide a new private absolute output directory for the isolated demo.")
		os.Exit(2)
	}
	dir := os.Args[1]
	public, private, err := ed25519.GenerateKey(rand.Reader)
	issuer := platform.ApplicationIssuerInput{Namespace: "synthetic-app-registry", Expires: time.Now().UTC().Add(3 * time.Hour), Key: base64.RawURLEncoding.EncodeToString(public)}
	if suite {
		issuer.Namespace = "synthetic-test-registry"
	}
	if err != nil || !writeNew(dir, "issuer-public.json", issuer) {
		fmt.Fprintln(os.Stderr, "Could not create the public registration file.")
		os.Exit(1)
	}
	fmt.Println("In the isolated tenant, register issuer-public.json. Enter issuer ID, tenant ID, user ID, project ID and current project version, separated by spaces.")
	var value platform.ApplicationStatement
	if _, err := fmt.Fscan(os.Stdin, &value.Issuer, &value.Tenant, &value.User, &value.Project, &value.Version); err != nil ||
		!platform.ValidID(value.Issuer) || !platform.ValidID(value.Tenant) || !platform.ValidID(value.User) || !platform.ValidID(value.Project) || value.Version < 1 {
		fmt.Fprintln(os.Stderr, "Use five registration fields. No credentials are needed.")
		os.Exit(2)
	}
	now := time.Now().Unix()
	value.Audience, value.Purpose = "runisle.project-identity/v1", "bind_external_application"
	value.Namespace, value.App, value.Nonce = issuer.Namespace, "synthetic-app-41", platform.NewID("nonce")
	if suite {
		value.Purpose, value.App, value.Suite = "bind_test_suite", "", "synthetic-suite-1"
		fmt.Println("Enter the previous suite identity ID for a replacement, or a dash for first registration.")
		if _, err = fmt.Fscan(os.Stdin, &value.Replaces); err != nil || value.Replaces != "-" && !platform.ValidID(value.Replaces) {
			fmt.Fprintln(os.Stderr, "Invalid predecessor.")
			os.Exit(2)
		}
		if value.Replaces == "-" {
			value.Replaces = ""
		}
	}
	value.Issued, value.BindBefore, value.Expires = now, now+240, now+3600
	proof := platform.ApplicationAttestation{Statement: value, Signature: base64.RawURLEncoding.EncodeToString(ed25519.Sign(private, value.SigningPayload()))}
	clear(private)
	if !writeNew(dir, "statement.json", proof) {
		fmt.Fprintln(os.Stderr, "Could not create a private assertion file.")
		os.Exit(1)
	}
	fmt.Println("Use statement.json in the demo project within four minutes. Retire the demo issuer when finished.")
}
