package security

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	caCertFile    = "ca.crt"
	caKeyFile     = "ca.key"
	hubCertFile   = "hub.crt"
	hubKeyFile    = "hub.key"
	agentCertFile = "agent.crt"
	agentKeyFile  = "agent.key"
	agentCAFile   = "ca.crt"
)

var (
	ErrInvalidToken = errors.New("security: invalid or expired enrollment token")
	ErrNoRootCA     = errors.New("security: root CA not initialized")
	ErrNotEnrolled  = errors.New("security: agent identity not enrolled")
)

// CertFingerprint returns the lowercase SHA-256 hex fingerprint of a DER certificate.
func CertFingerprint(der []byte) string {
	sum := sha256.Sum256(der)
	return hex.EncodeToString(sum[:])
}

type hubCAImpl struct {
	mu           sync.Mutex
	dataDir      string
	validityDays int
	caCert       *x509.Certificate
	caCertPEM    []byte
	caKey        *ecdsa.PrivateKey
	hubCert      tls.Certificate
	tokens       map[string]EnrollmentToken
}

// NewHubCA creates a HubCA backed by files in dataDir.
func NewHubCA(dataDir string, validityDays int) HubCA {
	if validityDays <= 0 {
		validityDays = 365
	}
	return &hubCAImpl{
		dataDir:      dataDir,
		validityDays: validityDays,
		tokens:       make(map[string]EnrollmentToken),
	}
}

func (c *hubCAImpl) EnsureRootCA(ctx context.Context) error {
	_ = ctx
	c.mu.Lock()
	defer c.mu.Unlock()

	if err := os.MkdirAll(c.dataDir, 0o700); err != nil {
		return fmt.Errorf("create CA dir: %w", err)
	}

	caCertPath := filepath.Join(c.dataDir, caCertFile)
	caKeyPath := filepath.Join(c.dataDir, caKeyFile)
	if certPEM, err := os.ReadFile(caCertPath); err == nil {
		if keyPEM, err := os.ReadFile(caKeyPath); err == nil {
			cert, key, err := parseCertAndKey(certPEM, keyPEM)
			if err != nil {
				return fmt.Errorf("parse existing root CA: %w", err)
			}
			c.caCert = cert
			c.caCertPEM = certPEM
			c.caKey = key
			return c.ensureHubLeafLocked()
		}
	}

	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	serial, err := randomSerial()
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "AntPort Root CA", Organization: []string{"AntPort"}},
		NotBefore:             now.Add(-5 * time.Minute),
		NotAfter:              now.AddDate(10, 0, 0),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLen:            1,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		return err
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return err
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyDER, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		return err
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})

	if err := os.WriteFile(caCertPath, certPEM, 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(caKeyPath, keyPEM, 0o600); err != nil {
		return err
	}
	c.caCert = cert
	c.caCertPEM = certPEM
	c.caKey = priv
	return c.ensureHubLeafLocked()
}

func (c *hubCAImpl) ensureHubLeafLocked() error {
	hubCertPath := filepath.Join(c.dataDir, hubCertFile)
	hubKeyPath := filepath.Join(c.dataDir, hubKeyFile)
	if certPEM, err := os.ReadFile(hubCertPath); err == nil {
		if keyPEM, err := os.ReadFile(hubKeyPath); err == nil {
			pair, err := tls.X509KeyPair(certPEM, keyPEM)
			if err == nil {
				c.hubCert = pair
				return nil
			}
		}
	}

	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	serial, err := randomSerial()
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "antportd", Organization: []string{"AntPort"}},
		NotBefore:    now.Add(-5 * time.Minute),
		NotAfter:     now.AddDate(0, 0, c.validityDays),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		DNSNames:     []string{"localhost", "antportd"},
		IPAddresses:  localCandidateIPs(true),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, c.caCert, &priv.PublicKey, c.caKey)
	if err != nil {
		return err
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyDER, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		return err
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	if err := os.WriteFile(hubCertPath, certPEM, 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(hubKeyPath, keyPEM, 0o600); err != nil {
		return err
	}
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return err
	}
	c.hubCert = pair
	return nil
}

func (c *hubCAImpl) CreateToken(ctx context.Context, ttl time.Duration) (EnrollmentToken, error) {
	_ = ctx
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.caCert == nil {
		return EnrollmentToken{}, ErrNoRootCA
	}
	if ttl <= 0 {
		ttl = 10 * time.Minute
	}
	var raw [4]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return EnrollmentToken{}, err
	}
	hx := strings.ToUpper(hex.EncodeToString(raw[:]))
	tok := EnrollmentToken{
		Token:     fmt.Sprintf("ANT-%s-%s", hx[:4], hx[4:]),
		ExpiresAt: time.Now().UTC().Add(ttl),
	}
	c.tokens[tok.Token] = tok
	return tok, nil
}

func (c *hubCAImpl) EnrollNode(ctx context.Context, token, nodeID string, csrPEM []byte) ([]byte, []byte, error) {
	_ = ctx
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.caCert == nil || c.caKey == nil {
		return nil, nil, ErrNoRootCA
	}
	norm := strings.ToUpper(strings.TrimSpace(token))
	tok, ok := c.tokens[norm]
	if !ok || tok.Used || time.Now().UTC().After(tok.ExpiresAt) {
		return nil, nil, ErrInvalidToken
	}

	block, _ := pem.Decode(csrPEM)
	if block == nil {
		return nil, nil, errors.New("security: invalid CSR PEM")
	}
	csr, err := x509.ParseCertificateRequest(block.Bytes)
	if err != nil {
		return nil, nil, fmt.Errorf("security: parse CSR: %w", err)
	}
	if err := csr.CheckSignature(); err != nil {
		return nil, nil, fmt.Errorf("security: CSR signature invalid: %w", err)
	}

	serial, err := randomSerial()
	if err != nil {
		return nil, nil, err
	}
	now := time.Now().UTC()
	cn := nodeID
	if cn == "" {
		cn = csr.Subject.CommonName
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName:   cn,
			Organization: []string{"AntPort-Agent"},
		},
		NotBefore:   now.Add(-5 * time.Minute),
		NotAfter:    now.AddDate(0, 0, c.validityDays),
		KeyUsage:    x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth},
		DNSNames:    []string{cn, "ant-agent"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, c.caCert, csr.PublicKey, c.caKey)
	if err != nil {
		return nil, nil, fmt.Errorf("security: sign leaf cert: %w", err)
	}

	tok.Used = true
	c.tokens[norm] = tok

	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	return certPEM, append([]byte(nil), c.caCertPEM...), nil
}

func (c *hubCAImpl) ServerTLSConfig() (*tls.Config, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.caCert == nil {
		return nil, ErrNoRootCA
	}
	pool := x509.NewCertPool()
	pool.AddCert(c.caCert)
	return &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{c.hubCert},
		ClientCAs:    pool,
		// RequestClientCert lets the single control port serve both /enroll (no cert)
		// and persistent mTLS control streams (strictly verified against Root CA).
		ClientAuth: tls.RequestClientCert,
	}, nil
}

// VerifyPeerCerts verifies a peer certificate chain against the Hub's Root CA.
func (c *hubCAImpl) VerifyPeerCerts(certs []*x509.Certificate) error {
	c.mu.Lock()
	ca := c.caCert
	c.mu.Unlock()
	if ca == nil {
		return ErrNoRootCA
	}
	if len(certs) == 0 {
		return errors.New("security: missing peer certificate")
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	intermediates := x509.NewCertPool()
	for _, ic := range certs[1:] {
		intermediates.AddCert(ic)
	}
	_, err := certs[0].Verify(x509.VerifyOptions{
		Roots:         roots,
		Intermediates: intermediates,
		KeyUsages:     []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	})
	return err
}

func (c *hubCAImpl) CACertPEM() []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]byte(nil), c.caCertPEM...)
}

type agentIdentityImpl struct {
	mu       sync.Mutex
	dataDir  string
	identity *NodeIdentity
	privKey  *ecdsa.PrivateKey
}

// NewAgentIdentity creates an AgentIdentityProvider persisting credentials in dataDir.
func NewAgentIdentity(dataDir string) AgentIdentityProvider {
	return &agentIdentityImpl{dataDir: dataDir}
}

func (a *agentIdentityImpl) LoadOrCreateCSR(nodeID, name string) (*NodeIdentity, []byte, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	if err := os.MkdirAll(a.dataDir, 0o700); err != nil {
		return nil, nil, err
	}

	certPath := filepath.Join(a.dataDir, agentCertFile)
	keyPath := filepath.Join(a.dataDir, agentKeyFile)
	caPath := filepath.Join(a.dataDir, agentCAFile)

	if certPEM, err := os.ReadFile(certPath); err == nil {
		if keyPEM, err := os.ReadFile(keyPath); err == nil {
			if caPEM, err := os.ReadFile(caPath); err == nil {
				cert, key, err := parseCertAndKey(certPEM, keyPEM)
				if err == nil {
					a.privKey = key
					a.identity = &NodeIdentity{
						NodeID:          cert.Subject.CommonName,
						CertPEM:         certPEM,
						KeyPEM:          keyPEM,
						CACertPEM:       caPEM,
						CertFingerprint: CertFingerprint(cert.Raw),
					}
					return a.identity, nil, nil
				}
			}
		}
	}

	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	keyDER, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		return nil, nil, err
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	if err := os.WriteFile(keyPath, keyPEM, 0o600); err != nil {
		return nil, nil, err
	}
	a.privKey = priv

	cn := nodeID
	if cn == "" {
		cn = name
	}
	csrDER, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{
		Subject: pkix.Name{CommonName: cn, Organization: []string{"AntPort-Agent"}},
	}, priv)
	if err != nil {
		return nil, nil, err
	}
	csrPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: csrDER})
	return nil, csrPEM, nil
}

func (a *agentIdentityImpl) SaveEnrolledCert(nodeID string, certPEM, caPEM []byte) (*NodeIdentity, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	if err := os.MkdirAll(a.dataDir, 0o700); err != nil {
		return nil, err
	}
	keyPath := filepath.Join(a.dataDir, agentKeyFile)
	keyPEM, err := os.ReadFile(keyPath)
	if err != nil {
		return nil, err
	}
	cert, _, err := parseCertAndKey(certPEM, keyPEM)
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(a.dataDir, agentCertFile), certPEM, 0o644); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(a.dataDir, agentCAFile), caPEM, 0o644); err != nil {
		return nil, err
	}
	if nodeID == "" {
		nodeID = cert.Subject.CommonName
	}
	a.identity = &NodeIdentity{
		NodeID:          nodeID,
		CertPEM:         append([]byte(nil), certPEM...),
		KeyPEM:          keyPEM,
		CACertPEM:       append([]byte(nil), caPEM...),
		CertFingerprint: CertFingerprint(cert.Raw),
	}
	return a.identity, nil
}

func (a *agentIdentityImpl) HubClientTLSConfig() (*tls.Config, error) {
	return a.buildTLSConfig(true, nil)
}

func (a *agentIdentityImpl) PeerServerTLSConfig(verifyPeer func(fingerprint string) error) (*tls.Config, error) {
	cfg, err := a.buildTLSConfig(false, verifyPeer)
	if err != nil {
		return nil, err
	}
	cfg.ClientAuth = tls.RequireAndVerifyClientCert
	return cfg, nil
}

func (a *agentIdentityImpl) PeerClientTLSConfig(expectedFingerprint string) (*tls.Config, error) {
	want := strings.ToLower(strings.TrimSpace(expectedFingerprint))
	return a.buildTLSConfig(true, func(fp string) error {
		if want != "" && !strings.EqualFold(fp, want) {
			return fmt.Errorf("security: peer fingerprint mismatch: got %s, want %s", fp, want)
		}
		return nil
	})
}

func (a *agentIdentityImpl) buildTLSConfig(clientSide bool, verifyPeer func(fingerprint string) error) (*tls.Config, error) {
	a.mu.Lock()
	id := a.identity
	a.mu.Unlock()
	if id == nil {
		return nil, ErrNotEnrolled
	}
	pair, err := tls.X509KeyPair(id.CertPEM, id.KeyPEM)
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(id.CACertPEM) {
		return nil, errors.New("security: failed to parse CA certificate PEM")
	}
	cfg := &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{pair},
	}
	if clientSide {
		cfg.RootCAs = pool
		// Skip DNS/IP SAN matching because LAN agents connect by dynamic IPs;
		// trust is enforced strictly by Hub Root CA + pinned SHA-256 fingerprint.
		cfg.InsecureSkipVerify = true
		cfg.VerifyPeerCertificate = func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
			return verifyChainAndFingerprint(rawCerts, pool, verifyPeer)
		}
	} else {
		cfg.ClientCAs = pool
		cfg.VerifyPeerCertificate = func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
			return verifyChainAndFingerprint(rawCerts, pool, verifyPeer)
		}
	}
	return cfg, nil
}

func verifyChainAndFingerprint(rawCerts [][]byte, roots *x509.CertPool, cb func(string) error) error {
	if len(rawCerts) == 0 {
		return errors.New("security: missing peer certificate")
	}
	certs := make([]*x509.Certificate, 0, len(rawCerts))
	for _, raw := range rawCerts {
		c, err := x509.ParseCertificate(raw)
		if err != nil {
			return err
		}
		certs = append(certs, c)
	}
	intermediates := x509.NewCertPool()
	for _, c := range certs[1:] {
		intermediates.AddCert(c)
	}
	if _, err := certs[0].Verify(x509.VerifyOptions{
		Roots:         roots,
		Intermediates: intermediates,
		KeyUsages:     []x509.ExtKeyUsage{x509.ExtKeyUsageAny},
	}); err != nil {
		return fmt.Errorf("security: certificate chain rejected: %w", err)
	}
	if cb != nil {
		return cb(CertFingerprint(certs[0].Raw))
	}
	return nil
}

func parseCertAndKey(certPEM, keyPEM []byte) (*x509.Certificate, *ecdsa.PrivateKey, error) {
	cb, _ := pem.Decode(certPEM)
	if cb == nil {
		return nil, nil, errors.New("invalid cert PEM")
	}
	cert, err := x509.ParseCertificate(cb.Bytes)
	if err != nil {
		return nil, nil, err
	}
	kb, _ := pem.Decode(keyPEM)
	if kb == nil {
		return nil, nil, errors.New("invalid key PEM")
	}
	key, err := x509.ParseECPrivateKey(kb.Bytes)
	if err != nil {
		return nil, nil, err
	}
	return cert, key, nil
}

func randomSerial() (*big.Int, error) {
	return rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
}

func localCandidateIPs(includeLoopback bool) []net.IP {
	var ips []net.IP
	if includeLoopback {
		ips = append(ips, net.ParseIP("127.0.0.1"), net.ParseIP("::1"))
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		return ips
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			ipNet, ok := addr.(*net.IPNet)
			if !ok || ipNet.IP == nil {
				continue
			}
			ip4 := ipNet.IP.To4()
			if ip4 == nil || ip4.IsLoopback() || ip4.IsLinkLocalUnicast() {
				continue
			}
			ips = append(ips, ip4)
		}
	}
	return ips
}
