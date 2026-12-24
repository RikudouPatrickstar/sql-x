package db

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type testCA struct {
	cert *x509.Certificate
	key  ed25519.PrivateKey
	pool *x509.CertPool
	pem  []byte
}

func newTestCA(t *testing.T, name string) *testCA {
	t.Helper()
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("生成 CA 密钥失败：%v", err)
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: name},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, publicKey, privateKey)
	if err != nil {
		t.Fatalf("签发 CA 证书失败：%v", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("解析 CA 证书失败：%v", err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	return &testCA{cert: cert, key: privateKey, pool: pool, pem: pemBytes}
}

func (ca *testCA) issueServerCert(t *testing.T, dnsNames []string, ipAddresses []net.IP, notBefore, notAfter time.Time) (der []byte, cert *x509.Certificate) {
	t.Helper()
	publicKey, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("生成服务器密钥失败：%v", err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: "db server"},
		NotBefore:    notBefore,
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     dnsNames,
		IPAddresses:  ipAddresses,
	}
	der, err = x509.CreateCertificate(rand.Reader, template, ca.cert, publicKey, ca.key)
	if err != nil {
		t.Fatalf("签发服务器证书失败：%v", err)
	}
	cert, err = x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("解析服务器证书失败：%v", err)
	}
	return der, cert
}

func writePEMFile(t *testing.T, data []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("写入 CA 文件失败：%v", err)
	}
	return path
}

func TestLoadRootCAs(t *testing.T) {
	t.Parallel()

	ca := newTestCA(t, "test root")
	pool, err := loadRootCAs(writePEMFile(t, ca.pem))
	if err != nil {
		t.Fatalf("加载有效 CA 文件失败：%v", err)
	}
	if pool == nil {
		t.Fatal("加载 CA 后证书池不应为 nil")
	}

	if _, err := loadRootCAs(filepath.Join(t.TempDir(), "missing.pem")); err == nil || !strings.Contains(err.Error(), "读取 CA 证书文件") {
		t.Fatalf("不存在的 CA 文件应报错：%v", err)
	}

	invalid := writePEMFile(t, []byte("not a certificate"))
	if _, err := loadRootCAs(invalid); err == nil || !strings.Contains(err.Error(), "不包含有效的 PEM 证书") {
		t.Fatalf("无效 CA 文件应报错：%v", err)
	}

	systemPool, err := loadRootCAs("")
	if err != nil || systemPool == nil {
		t.Fatalf("加载系统根证书失败：pool=%v err=%v", systemPool, err)
	}
}

func TestVerifyCertificateChain(t *testing.T) {
	t.Parallel()

	ca := newTestCA(t, "issuing ca")
	otherCA := newTestCA(t, "other ca")
	now := time.Now()
	validDER, _ := ca.issueServerCert(t, []string{"db.example.test"}, []net.IP{net.ParseIP("127.0.0.1")}, now.Add(-time.Hour), now.Add(time.Hour))
	otherHostDER, _ := ca.issueServerCert(t, []string{"unrelated.example.test"}, nil, now.Add(-time.Hour), now.Add(time.Hour))
	untrustedDER, _ := otherCA.issueServerCert(t, []string{"db.example.test"}, nil, now.Add(-time.Hour), now.Add(time.Hour))
	expiredDER, _ := ca.issueServerCert(t, []string{"db.example.test"}, nil, now.Add(-2*time.Hour), now.Add(-time.Hour))

	if err := verifyCertificateChain([][]byte{validDER}, ca.pool); err != nil {
		t.Fatalf("有效证书链应通过校验：%v", err)
	}
	// verify-ca 不校验主机名，因此任意 DNS 名称只要证书链有效就应通过。
	if err := verifyCertificateChain([][]byte{otherHostDER}, ca.pool); err != nil {
		t.Fatalf("verify-ca 不应校验主机名：%v", err)
	}
	if err := verifyCertificateChain([][]byte{untrustedDER}, ca.pool); err == nil {
		t.Fatal("非受信 CA 签发的证书应被拒绝")
	}
	if err := verifyCertificateChain([][]byte{expiredDER}, ca.pool); err == nil {
		t.Fatal("过期证书应被拒绝")
	}
	if err := verifyCertificateChain(nil, ca.pool); err == nil || !strings.Contains(err.Error(), "未提供证书") {
		t.Fatalf("未提供证书应报错：%v", err)
	}
	if err := verifyCertificateChain([][]byte{[]byte("garbage")}, ca.pool); err == nil || !strings.Contains(err.Error(), "解析服务器证书失败") {
		t.Fatalf("非法证书应报错：%v", err)
	}
}

func TestTLSConfigsByMode(t *testing.T) {
	t.Parallel()

	ca := newTestCA(t, "issuing ca")
	caFile := writePEMFile(t, ca.pem)
	now := time.Now()
	serverDER, _ := ca.issueServerCert(t, []string{"db.example.test"}, nil, now.Add(-time.Hour), now.Add(time.Hour))

	insecure, err := standardTLSConfig("db.example.test", "require", "")
	if err != nil {
		t.Fatalf("require 配置失败：%v", err)
	}
	if !insecure.InsecureSkipVerify || insecure.ServerName != "db.example.test" || insecure.MinVersion != tls.VersionTLS12 {
		t.Fatalf("require 配置不符合预期：%+v", insecure)
	}
	if !insecure.DynamicRecordSizingDisabled {
		t.Fatal("require 配置应禁用动态记录分片以兼容 SQL Server")
	}

	verifyCA, err := standardTLSConfig("db.example.test", "verify-ca", caFile)
	if err != nil {
		t.Fatalf("verify-ca 配置失败：%v", err)
	}
	if !verifyCA.InsecureSkipVerify || verifyCA.VerifyPeerCertificate == nil || verifyCA.RootCAs == nil {
		t.Fatalf("verify-ca 应由 VerifyPeerCertificate 校验证书链：%+v", verifyCA)
	}
	if err := verifyCA.VerifyPeerCertificate([][]byte{serverDER}, nil); err != nil {
		t.Fatalf("verify-ca 回调应接受受信 CA 签发的证书：%v", err)
	}

	verifyFull, err := standardTLSConfig("db.example.test", "verify-full", caFile)
	if err != nil {
		t.Fatalf("verify-full 配置失败：%v", err)
	}
	if verifyFull.InsecureSkipVerify || verifyFull.RootCAs == nil || verifyFull.ServerName != "db.example.test" {
		t.Fatalf("verify-full 应执行标准完整校验：%+v", verifyFull)
	}
	if verifyFull.VerifyPeerCertificate != nil {
		t.Fatal("verify-full 不应设置自定义 VerifyPeerCertificate")
	}

	if _, err := standardTLSConfig("db.example.test", "disable", ""); err == nil {
		t.Fatal("standardTLSConfig 不应处理 disable 模式")
	}
}

// TestVerifyCAHandshake 通过内存管道执行一次真实 TLS 握手，确认 verify-ca
// 接受“证书链有效但主机名不匹配”的服务器，而 verify-full 会拒绝。
func TestVerifyCAHandshake(t *testing.T) {
	t.Parallel()

	ca := newTestCA(t, "issuing ca")
	caFile := writePEMFile(t, ca.pem)
	now := time.Now()
	// 服务端证书由受信 CA 签发，但 DNS 名称与客户端连接使用的主机名不同。
	serverCert := issueServerTLSCert(t, ca, now)

	serverConfig := &tls.Config{
		Certificates: []tls.Certificate{serverCert},
		MinVersion:   tls.VersionTLS12,
	}

	handshake := func(clientConfig *tls.Config) error {
		clientConn, serverConn := net.Pipe()
		// 数据量很小，设置截止时间避免握手失败时任何一方永久阻塞。
		deadline := time.Now().Add(2 * time.Second)
		_ = clientConn.SetDeadline(deadline)
		_ = serverConn.SetDeadline(deadline)

		serverErr := make(chan error, 1)
		go func() {
			server := tls.Server(serverConn, serverConfig)
			err := server.Handshake()
			_ = serverConn.Close()
			serverErr <- err
		}()

		client := tls.Client(clientConn, clientConfig)
		err := client.Handshake()
		_ = clientConn.Close()
		<-serverErr
		return err
	}

	verifyCA, err := standardTLSConfig("db.example.test", "verify-ca", caFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := handshake(verifyCA); err != nil {
		t.Fatalf("verify-ca 应接受证书链有效但主机名不匹配的服务器：%v", err)
	}

	verifyFull, err := standardTLSConfig("db.example.test", "verify-full", caFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := handshake(verifyFull); err == nil {
		t.Fatal("verify-full 应拒绝主机名不匹配的证书")
	}

	// 主机名匹配时 verify-full 应成功。
	matchingFull, err := standardTLSConfig("other-name.example.test", "verify-full", caFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := handshake(matchingFull); err != nil {
		t.Fatalf("主机名匹配时 verify-full 应成功：%v", err)
	}
}

// issueServerTLSCert 生成同时包含证书和对应私钥的服务端证书。
func issueServerTLSCert(t *testing.T, ca *testCA, now time.Time) tls.Certificate {
	t.Helper()
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("生成服务器密钥失败：%v", err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(42),
		Subject:      pkix.Name{CommonName: "other-name.example.test"},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"other-name.example.test"},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, ca.cert, publicKey, ca.key)
	if err != nil {
		t.Fatalf("签发服务器证书失败：%v", err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: privateKey}
}
