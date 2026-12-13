package auth

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"strings"
)

// logSigner signs entries of the access log with auth.signingKey. It
// signs through crypto.Signer, the two methods (sign, public key) a key
// kept in a KMS also offers.
type logSigner struct {
	signer crypto.Signer
	public *ecdsa.PublicKey
	// id is the key's fingerprint (keyID), which the entries it signs name.
	id string
}

// parseSigningKey parses an ECDSA P-256 private key in PKCS#8 PEM. Its
// errors never show the key: they complete a sentence that begins with the
// setting's name.
func parseSigningKey(s string) (*logSigner, error) {
	der, err := pemBlock(s, "PRIVATE KEY", "a PKCS#8 private key")
	if err != nil {
		return nil, err
	}
	k, err := x509.ParsePKCS8PrivateKey(der)
	if err != nil {
		return nil, errors.New("is not a PKCS#8 private key")
	}
	ec, ok := k.(*ecdsa.PrivateKey)
	if !ok || ec.Curve != elliptic.P256() {
		return nil, errors.New("must be an ECDSA P-256 key")
	}
	return &logSigner{signer: ec, public: &ec.PublicKey, id: keyID(&ec.PublicKey)}, nil
}

// parsePublicKey parses an ECDSA P-256 public key in PEM ("PUBLIC KEY").
func parsePublicKey(s string) (*ecdsa.PublicKey, error) {
	der, err := pemBlock(s, "PUBLIC KEY", "a public key")
	if err != nil {
		return nil, err
	}
	k, err := x509.ParsePKIXPublicKey(der)
	if err != nil {
		return nil, errors.New("is not a public key")
	}
	ec, ok := k.(*ecdsa.PublicKey)
	if !ok || ec.Curve != elliptic.P256() {
		return nil, errors.New("must be an ECDSA P-256 key")
	}
	return ec, nil
}

// pemBlock returns the bytes of the one PEM block of s, which must be of
// type typ (a what).
func pemBlock(s, typ, what string) ([]byte, error) {
	block, rest := pem.Decode([]byte(strings.TrimSpace(s)))
	if block == nil || len(bytes.TrimSpace(rest)) > 0 {
		return nil, fmt.Errorf("must be %s in PEM", what)
	}
	if block.Type != typ {
		return nil, fmt.Errorf("must be %s (PEM %q), not %q", what, typ, block.Type)
	}
	return block.Bytes, nil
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
// the signature (ASN.1, base64) of its SHA-256. With a nil s it is unsigned.
func (s *logSigner) record(body []byte) ([]byte, error) {
	var b bytes.Buffer
	b.WriteString(`{"body":`)
	b.Write(body)
	if s != nil {
		digest := sha256.Sum256(body)
		sig, err := s.signer.Sign(rand.Reader, digest[:], crypto.SHA256)
		if err != nil {
			return nil, fmt.Errorf("could not sign an access log entry: %w", err)
		}
		b.WriteString(`,"sig":"`)
		b.WriteString(base64.StdEncoding.EncodeToString(sig))
		b.WriteByte('"')
	}
	b.WriteByte('}')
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
