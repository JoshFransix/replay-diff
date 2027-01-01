package gateway

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha1"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"math/big"
	"strings"
	"sync"
	"time"
	"unicode/utf16"
)

const certLife = 24 * time.Hour

// CA signs certificates for the hosts an app calls. It is made for one run and
// trusted only inside that run's containers.
type CA struct {
	CertPEM []byte `json:"cert"`
	KeyPEM  []byte `json:"key"`
}

func NewCA() (CA, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return CA{}, err
	}
	t, err := template("Replay Diff run CA")
	if err != nil {
		return CA{}, err
	}
	t.IsCA, t.BasicConstraintsValid = true, true
	t.KeyUsage = x509.KeyUsageCertSign | x509.KeyUsageCRLSign
	der, err := x509.CreateCertificate(rand.Reader, t, t, &key.PublicKey, key)
	if err != nil {
		return CA{}, err
	}
	rawKey, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return CA{}, err
	}
	return CA{
		CertPEM: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		KeyPEM:  pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: rawKey}),
	}, nil
}

func template(organization string) (*x509.Certificate, error) {
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	if err != nil {
		return nil, err
	}
	now := time.Now()
	return &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{Organization: []string{organization}},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(certLife),
	}, nil
}

// TrustStorePassword protects nothing, a trust store holds no secret. Java needs one
// to check the file.
const TrustStorePassword = "changeit"

// TrustStore returns the CA as a Java key store. Writing the format here means the
// app image does not need keytool.
func (c CA) TrustStore() ([]byte, error) {
	block, _ := pem.Decode(c.CertPEM)
	if block == nil {
		return nil, errors.New("the run CA is not valid PEM")
	}
	var b bytes.Buffer
	put := func(v any) { binary.Write(&b, binary.BigEndian, v) }
	text := func(s string) { put(uint16(len(s))); b.WriteString(s) }
	put(uint32(0xFEEDFEED))
	put(uint32(2)) // format version
	put(uint32(1)) // number of entries
	put(uint32(2)) // entry type: trusted certificate
	text("replay-diff")
	put(time.Now().UnixMilli())
	text("X.509")
	put(uint32(len(block.Bytes)))
	b.Write(block.Bytes)

	h := sha1.New()
	binary.Write(h, binary.BigEndian, utf16.Encode([]rune(TrustStorePassword)))
	h.Write([]byte("Mighty Aphrodite"))
	h.Write(b.Bytes())
	return h.Sum(b.Bytes()), nil
}

// issuer hands out one certificate per host, all with the same key.
type issuer struct {
	ca    tls.Certificate
	root  *x509.Certificate
	key   *ecdsa.PrivateKey
	mu    sync.Mutex
	certs map[string]*tls.Certificate
}

func newIssuer(c CA) (*issuer, error) {
	pair, err := tls.X509KeyPair(c.CertPEM, c.KeyPEM)
	if err != nil {
		return nil, err
	}
	root, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return nil, err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	return &issuer{ca: pair, root: root, key: key, certs: map[string]*tls.Certificate{}}, nil
}

func (i *issuer) certificate(host string) (*tls.Certificate, error) {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if host == "" {
		return nil, errors.New("the client did not say which host it wants")
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	if c, ok := i.certs[host]; ok {
		return c, nil
	}
	t, err := template("Replay Diff")
	if err != nil {
		return nil, err
	}
	t.DNSNames = []string{host}
	t.KeyUsage = x509.KeyUsageDigitalSignature
	t.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
	der, err := x509.CreateCertificate(rand.Reader, t, i.root, &i.key.PublicKey, i.ca.PrivateKey)
	if err != nil {
		return nil, err
	}
	c := &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: i.key}
	i.certs[host] = c
	return c, nil
}
