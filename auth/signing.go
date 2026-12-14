package auth

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"fmt"
)

// logSigner signs entries of the access log with the key derived from
// auth.secret (deriveSigner). It signs through crypto.Signer, the two
// methods (sign, public key) a key kept in a KMS also offers.
type logSigner struct {
	signer crypto.Signer
	public *ecdsa.PublicKey
	// id is the key's fingerprint (keyID), which the entries it signs name.
	id string
}

// keyID returns a signing key's fingerprint: the first 16 hex digits of
// the SHA-256 of its public key (PKIX DER).
func keyID(pub *ecdsa.PublicKey) string {
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		// only for keys of curves x509 does not know, which parsing refuses
		panic(err)
	}
	sum := sha256.Sum256(der)
	return hex.EncodeToString(sum[:8])
}

// hashBody returns the hash of an entry's body, as stored: what the next
// entry holds as Prev.
func hashBody(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

// record returns what is stored of the entry whose body is body: the body
// as written, so that the signature covers exactly the bytes stored, and
// the signature (ASN.1, base64) of its SHA-256.
func (s *logSigner) record(body []byte) ([]byte, error) {
	digest := sha256.Sum256(body)
	sig, err := s.signer.Sign(rand.Reader, digest[:], crypto.SHA256)
	if err != nil {
		return nil, fmt.Errorf("could not sign an access log entry: %w", err)
	}
	var b bytes.Buffer
	b.WriteString(`{"body":`)
	b.Write(body)
	b.WriteString(`,"sig":"`)
	b.WriteString(base64.StdEncoding.EncodeToString(sig))
	b.WriteString(`"}`)
	return b.Bytes(), nil
}

// verifySig reports whether sig is pub's signature of body (see record).
func verifySig(pub *ecdsa.PublicKey, body []byte, sig string) bool {
	raw, err := base64.StdEncoding.DecodeString(sig)
	if err != nil {
		return false
	}
	digest := sha256.Sum256(body)
	return ecdsa.VerifyASN1(pub, digest[:], raw)
}
