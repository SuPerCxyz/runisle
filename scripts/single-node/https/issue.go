// Run once in a fresh private directory. Never persist the signing key.
package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"net"
	"os"
	"time"
)

func must(e error) {
	if e != nil {
		panic("certificate issuance failed")
	}
}
func certfile(name, role string, data []byte) {
	f, e := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	must(e)
	must(pem.Encode(f, &pem.Block{Type: role, Bytes: data}))
	must(f.Sync())
	must(f.Close())
}
func issue(names []string) {
	now := time.Now().UTC().Truncate(time.Second)
	signing, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must(err)
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must(err)
	ca := &x509.Certificate{
		Subject:   pkix.Name{CommonName: "RunIsle local console " + now.Format("20060102-150405")},
		NotBefore: now.Add(-10 * time.Minute), NotAfter: now.Add(31 * 24 * time.Hour),
		BasicConstraintsValid: true, IsCA: true, MaxPathLenZero: true, KeyUsage: x509.KeyUsageCertSign,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, PermittedDNSDomainsCritical: true, PermittedDNSDomains: []string{"localhost"},
	}
	leaf := &x509.Certificate{Subject: pkix.Name{CommonName: "RunIsle local console"},
		NotBefore: ca.NotBefore, NotAfter: now.Add(30 * 24 * time.Hour), BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, DNSNames: []string{"localhost"}}
	for _, host := range names {
		if host == "localhost" {
			continue
		}
		ip := net.ParseIP(host).To4()
		ca.PermittedIPRanges = append(ca.PermittedIPRanges, &net.IPNet{IP: ip, Mask: net.CIDRMask(32, 32)})
		leaf.IPAddresses = append(leaf.IPAddresses, ip)
	}
	caRaw, err := x509.CreateCertificate(rand.Reader, ca, ca, &signing.PublicKey, signing)
	must(err)
	root, err := x509.ParseCertificate(caRaw)
	must(err)
	serverRaw, err := x509.CreateCertificate(rand.Reader, leaf, root, &leafKey.PublicKey, signing)
	must(err)
	keyRaw, err := x509.MarshalPKCS8PrivateKey(leafKey)
	must(err)
	must(os.Mkdir("identity", 0700))
	certfile("identity/server-key.pem", "PRIVATE KEY", keyRaw)
	certfile("identity/server.crt", "CERTIFICATE", serverRaw)
	certfile("identity/runisle-local-ca.crt", "CERTIFICATE", caRaw)
}
