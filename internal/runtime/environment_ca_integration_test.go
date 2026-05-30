//go:build integration
// +build integration

package runtime

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/kong/koda/internal/cacert"
	"github.com/kong/koda/internal/config"
	"github.com/kong/koda/internal/versions"
)

// TestCustomCACertIntegration 验证自定义 CA 证书的完整工作流
// 运行: go test -tags=integration ./internal/runtime -v -run TestCustomCACertIntegration
func TestCustomCACertIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test skipped in short mode")
	}

	// 创建临时目录和证书
	tmpDir := t.TempDir()
	caCertPath := filepath.Join(tmpDir, "test-ca.pem")

	// 生成自签名证书
	if err := generateSelfSignedCert(caCertPath); err != nil {
		t.Fatalf("生成证书失败: %v", err)
	}

	// 验证证书文件存在
	if _, err := os.Stat(caCertPath); err != nil {
		t.Fatalf("证书文件不存在: %v", err)
	}

	t.Run("证书挂载到正确位置", func(t *testing.T) {
		e := &Environment{
			cfg: &config.ProjectConfig{
				Runtime: config.RuntimeConfig{
					CustomCACert: caCertPath,
				},
				KongConfig: config.KongEnvConfig{
					Env: make(map[string]string),
				},
			},
			kv: &versions.KongVersion{},
		}
		e.kv.Env.Defaults = make(map[string]string)

		mounts := e.kongMounts("/tmp/project", true)

		// 找到 CA 证书挂载
		found := false
		for _, m := range mounts {
			if m.Target == cacert.RuntimeMountPath {
				found = true
				if m.Source != caCertPath {
					t.Errorf("挂载源 = %q, 期望 %q", m.Source, caCertPath)
				}
				if !m.ReadOnly {
					t.Error("挂载应该是只读的")
				}
				break
			}
		}
		if !found {
			t.Error("CA 证书挂载未找到")
		}
	})

	t.Run("环境变量正确设置", func(t *testing.T) {
		e := &Environment{
			cfg: &config.ProjectConfig{
				Runtime: config.RuntimeConfig{
					CustomCACert: caCertPath,
				},
				KongConfig: config.KongEnvConfig{
					Env: make(map[string]string),
				},
			},
			kv: &versions.KongVersion{},
		}
		e.kv.Env.Defaults = make(map[string]string)

		env := e.buildKongEnv(nil)
		envMap := toEnvMap(env)

		expectedVars := map[string]string{
			"SSL_CERT_FILE":       cacert.RuntimeMountPath,
			"CURL_CA_BUNDLE":      cacert.RuntimeMountPath,
			"NODE_EXTRA_CA_CERTS": cacert.RuntimeMountPath,
		}

		for varName, expectedVal := range expectedVars {
			actualVal, ok := envMap[varName]
			if !ok {
				t.Errorf("环境变量 %s 未设置", varName)
			} else if actualVal != expectedVal {
				t.Errorf("%s = %q, 期望 %q", varName, actualVal, expectedVal)
			}
		}
	})

	t.Run("未配置时不设置环境变量", func(t *testing.T) {
		e := &Environment{
			cfg: &config.ProjectConfig{
				Runtime: config.RuntimeConfig{}, // 未设置 CustomCACert
				KongConfig: config.KongEnvConfig{
					Env: make(map[string]string),
				},
			},
			kv: &versions.KongVersion{},
		}
		e.kv.Env.Defaults = make(map[string]string)

		env := e.buildKongEnv(nil)
		envMap := toEnvMap(env)

		restrictedVars := cacert.RuntimeEnvKeys()
		for _, varName := range restrictedVars {
			if _, ok := envMap[varName]; ok {
				t.Errorf("环境变量 %s 不应该被设置", varName)
			}
		}
	})
}

// generateSelfSignedCert 生成自签名证书用于测试
func generateSelfSignedCert(certPath string) error {
	// 生成 RSA 密钥
	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return err
	}

	// 创建证书模板
	template := x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject: pkix.Name{
			CommonName: "koda-test-ca",
		},
		NotBefore:             time.Now(),
		NotAfter:              time.Now().Add(24 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
	}

	// 自签名证书
	certBytes, err := x509.CreateCertificate(rand.Reader, &template, &template, &privateKey.PublicKey, privateKey)
	if err != nil {
		return err
	}

	// 写入 PEM 文件
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certBytes})
	return os.WriteFile(certPath, certPEM, 0o644)
}

// toEnvMap 将环境变量列表转换为 map
func toEnvMap(env []string) map[string]string {
	m := make(map[string]string)
	for _, pair := range env {
		for i := 0; i < len(pair); i++ {
			if pair[i] == '=' {
				m[pair[:i]] = pair[i+1:]
				break
			}
		}
	}
	return m
}
