package db

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
)

// 本文件集中构造各数据库驱动共用的 TLS 配置：
//
//   - disable：不启用 TLS；
//   - require：启用 TLS，但不校验证书；
//   - verify-ca：校验证书链，但不校验服务器主机名；
//   - verify-full：校验证书链和服务器主机名；
//   - prefer/allow：启用 TLS 且不校验证书，由驱动负责按各数据库语义回退。
//
// 所有自定义配置都限定最低 TLS 1.2。

const minimumTLSVersion = tls.VersionTLS12

// loadRootCAs 加载自定义 CA 文件；caFile 为空时返回系统根证书池。
func loadRootCAs(caFile string) (*x509.CertPool, error) {
	if caFile != "" {
		pemData, err := os.ReadFile(caFile)
		if err != nil {
			return nil, fmt.Errorf("读取 CA 证书文件 %s 失败：%w", caFile, err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pemData) {
			return nil, fmt.Errorf("CA 证书文件 %s 不包含有效的 PEM 证书", caFile)
		}
		return pool, nil
	}

	pool, err := x509.SystemCertPool()
	if err != nil {
		return nil, fmt.Errorf("加载系统根证书失败：%w", err)
	}
	if pool == nil {
		pool = x509.NewCertPool()
	}
	return pool, nil
}

// verifyCertificateChain 只校验证书链和有效期，不校验主机名，供 verify-ca
// 模式在 InsecureSkipVerify 为 true 时作为 VerifyPeerCertificate 回调使用。
func verifyCertificateChain(rawCerts [][]byte, roots *x509.CertPool) error {
	if len(rawCerts) == 0 {
		return errors.New("服务器未提供证书")
	}
	leaf, err := x509.ParseCertificate(rawCerts[0])
	if err != nil {
		return fmt.Errorf("解析服务器证书失败：%w", err)
	}
	intermediates := x509.NewCertPool()
	for _, raw := range rawCerts[1:] {
		cert, err := x509.ParseCertificate(raw)
		if err != nil {
			return fmt.Errorf("解析中间证书失败：%w", err)
		}
		intermediates.AddCert(cert)
	}
	if _, err := leaf.Verify(x509.VerifyOptions{
		Roots:         roots,
		Intermediates: intermediates,
		KeyUsages:     []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}); err != nil {
		return fmt.Errorf("校验证书链失败：%w", err)
	}
	return nil
}

// insecureTLSConfig 返回加密但不校验证书的配置，适用于 require、prefer、allow。
func insecureTLSConfig(host string) *tls.Config {
	return &tls.Config{
		ServerName:                  host,
		InsecureSkipVerify:          true, // require/prefer 模式按定义不校验证书。
		MinVersion:                  minimumTLSVersion,
		DynamicRecordSizingDisabled: true, // 兼容 SQL Server 对 TLS 记录分片的期望。
	}
}

// verifyCATLSConfig 返回只校验证书链的配置，主机名不参与校验。
func verifyCATLSConfig(host, caFile string) (*tls.Config, error) {
	roots, err := loadRootCAs(caFile)
	if err != nil {
		return nil, err
	}
	return &tls.Config{
		ServerName:                  host,
		RootCAs:                     roots,
		InsecureSkipVerify:          true, // 证书链由 VerifyPeerCertificate 校验，主机名不在 verify-ca 的校验范围内。
		MinVersion:                  minimumTLSVersion,
		DynamicRecordSizingDisabled: true, // 兼容 SQL Server 对 TLS 记录分片的期望。
		VerifyPeerCertificate: func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
			return verifyCertificateChain(rawCerts, roots)
		},
	}, nil
}

// verifyFullTLSConfig 返回校验证书链和主机名的标准配置。
func verifyFullTLSConfig(host, caFile string) (*tls.Config, error) {
	roots, err := loadRootCAs(caFile)
	if err != nil {
		return nil, err
	}
	return &tls.Config{
		ServerName:                  host,
		RootCAs:                     roots,
		MinVersion:                  minimumTLSVersion,
		DynamicRecordSizingDisabled: true, // 兼容 SQL Server 对 TLS 记录分片的期望。
	}, nil
}

// standardTLSConfig 根据模式构造使用标准证书校验语义的配置，适用于 MySQL、
// MariaDB 和 SQL Server 的 require、verify-ca、verify-full 模式。
func standardTLSConfig(host, mode, caFile string) (*tls.Config, error) {
	switch mode {
	case "require":
		return insecureTLSConfig(host), nil
	case "verify-ca":
		return verifyCATLSConfig(host, caFile)
	case "verify-full":
		return verifyFullTLSConfig(host, caFile)
	default:
		return nil, fmt.Errorf("不支持的 TLS 模式 %q", mode)
	}
}
