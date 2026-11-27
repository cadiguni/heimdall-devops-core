package netcheck

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cadiguni/heimdall-devops-core/internal/core"
)

type emitido struct {
	cert *x509.Certificate
	der  []byte
	key  *ecdsa.PrivateKey
}

var serial int64

// emitir cria um certificado assinado por pai (nil = autoassinado).
func emitir(t *testing.T, cn string, pai *emitido, ca bool, notAfter time.Time, ajuste func(*x509.Certificate)) *emitido {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serial++
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(serial),
		Subject:               pkix.Name{CommonName: cn},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              notAfter,
		BasicConstraintsValid: true,
		IsCA:                  ca,
	}
	if ca {
		tmpl.KeyUsage = x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature
	} else {
		tmpl.KeyUsage = x509.KeyUsageDigitalSignature
		tmpl.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
		tmpl.IPAddresses = []net.IP{net.ParseIP("127.0.0.1")}
		tmpl.DNSNames = []string{"site.exemplo.com"}
	}
	if ajuste != nil {
		ajuste(tmpl)
	}
	parentTmpl, parentKey := tmpl, key
	if pai != nil {
		parentTmpl, parentKey = pai.cert, pai.key
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, parentTmpl, &key.PublicKey, parentKey)
	if err != nil {
		t.Fatal(err)
	}
	c, _ := x509.ParseCertificate(der)
	return &emitido{cert: c, der: der, key: key}
}

type hierarquia struct {
	raiz, inter, folha *emitido
	pool               *x509.CertPool
}

func novaHierarquia(t *testing.T, folhaAjuste func(*x509.Certificate)) hierarquia {
	t.Helper()
	ano := time.Now().Add(365 * 24 * time.Hour)
	raiz := emitir(t, "Raiz Teste", nil, true, ano.Add(24*time.Hour*365), nil)
	inter := emitir(t, "Intermediaria Teste", raiz, true, ano, nil)
	folha := emitir(t, "site.exemplo.com", inter, false, ano, func(c *x509.Certificate) {
		c.IssuingCertificateURL = []string{"http://aia.exemplo.com/inter.cer"}
		if folhaAjuste != nil {
			folhaAjuste(c)
		}
	})
	pool := x509.NewCertPool()
	pool.AddCert(raiz.cert)
	return hierarquia{raiz, inter, folha, pool}
}

// servidorTLS serve a cadeia indicada (folha primeiro) e fecha.
func servidorTLS(t *testing.T, folha *emitido, cadeia ...*emitido) string {
	t.Helper()
	cert := tls.Certificate{Certificate: [][]byte{folha.der}, PrivateKey: folha.key}
	for _, c := range cadeia {
		cert.Certificate = append(cert.Certificate, c.der)
	}
	return servidor(t, nil, tlsHandshake(cert))
}

func TestCadeiaCompletaOK(t *testing.T) {
	h := novaHierarquia(t, nil)
	addr := servidorTLS(t, h.folha, h.inter)

	res := run(t, &Runner{RootCAs: h.pool}, core.Check{Type: "tls", Target: addr})[0]
	if res.Status != StatusOK || len(res.Cert.Chain) != 2 || len(res.Cert.Problems) != 0 {
		t.Errorf("res = %+v cert=%+v", res, res.Cert)
	}
}

// O caso clássico: o navegador abre, o curl e o Java não.
func TestCadeiaSemIntermediario(t *testing.T) {
	h := novaHierarquia(t, nil)
	addr := servidorTLS(t, h.folha) // só a folha

	var pedidos []string
	r := &Runner{RootCAs: h.pool, FetchIssuer: func(_ context.Context, url string) (*x509.Certificate, error) {
		pedidos = append(pedidos, url)
		return h.inter.cert, nil
	}}

	res := run(t, r, core.Check{Type: "tls", Target: addr})[0]
	if res.Status != StatusFail || !hasProblem(res.Cert, ProblemMissingIntermediate) {
		t.Fatalf("res = %+v cert=%+v", res, res.Cert)
	}
	if res.Cert.FetchedIntermediate != "Intermediaria Teste" || !strings.Contains(res.Detail, "fullchain") {
		t.Errorf("detail = %q", res.Detail)
	}
	if len(pedidos) != 1 || pedidos[0] != "http://aia.exemplo.com/inter.cer" {
		t.Errorf("AIA pedido = %v", pedidos)
	}
}

// Sem confiar na raiz, o AIA não fecha a cadeia: é CA desconhecida, não
// cadeia incompleta.
func TestCadeiaCAInterna(t *testing.T) {
	h := novaHierarquia(t, nil)
	addr := servidorTLS(t, h.folha, h.inter)

	r := &Runner{FetchIssuer: func(context.Context, string) (*x509.Certificate, error) {
		return nil, fmt.Errorf("não deveria precisar")
	}}
	res := run(t, r, core.Check{Type: "tls", Target: addr})[0]
	if res.Status != StatusFail || !hasProblem(res.Cert, ProblemUnknownAuthority) || !strings.Contains(res.Detail, "ca_file") {
		t.Errorf("res = %+v", res)
	}

	// Com o ca_file da raiz, fecha.
	pemPath := filepath.Join(t.TempDir(), "ca.pem")
	os.WriteFile(pemPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: h.raiz.der}), 0o600)
	pool, err := LoadCAFile(pemPath)
	if err != nil {
		t.Fatal(err)
	}
	spec := mustSpec(t, core.Check{Type: "tls", Target: addr, CAFile: pemPath})
	spec.Roots = pool
	res = (&Runner{}).Run(context.Background(), []Spec{spec})[0]
	if res.Status != StatusOK {
		t.Errorf("com ca_file: %+v", res)
	}
}

func TestCadeiaNomeErradoEIntermediarioVencido(t *testing.T) {
	ano := time.Now().Add(365 * 24 * time.Hour)
	raiz := emitir(t, "Raiz", nil, true, ano, nil)
	interVencido := emitir(t, "Inter Velho", raiz, true, ano, func(c *x509.Certificate) {
		c.NotBefore = time.Now().Add(-48 * time.Hour)
		c.NotAfter = time.Now().Add(-24 * time.Hour)
	})
	folha := emitir(t, "outro.exemplo.com", interVencido, false, ano, func(c *x509.Certificate) {
		c.IPAddresses = nil
		c.DNSNames = []string{"outro.exemplo.com"}
	})
	pool := x509.NewCertPool()
	pool.AddCert(raiz.cert)

	res := run(t, &Runner{RootCAs: pool}, core.Check{Type: "tls", Target: servidorTLS(t, folha, interVencido)})[0]
	if res.Status != StatusFail {
		t.Fatalf("res = %+v", res)
	}
	// Os dois problemas aparecem de uma vez.
	if !hasProblem(res.Cert, ProblemExpiredIntermediate) || !hasProblem(res.Cert, ProblemHostnameMismatch) {
		t.Errorf("problemas = %v (%s)", res.Cert.Problems, res.Detail)
	}
	if !strings.Contains(res.Detail, `"Inter Velho"`) || !strings.Contains(res.Detail, "outro.exemplo.com") {
		t.Errorf("detail = %q", res.Detail)
	}
}

func TestPortaQueNaoFalaTLS(t *testing.T) {
	// Como um servidor HTTP de verdade: lê o pedido antes de responder e
	// encerra só a escrita. Fechar com o ClientHello não lido manda RST, e no
	// Windows o RST descarta a resposta antes de o cliente lê-la (visto no CI).
	addr := servidor(t, nil, func(c net.Conn) {
		c.Read(make([]byte, 4096))
		c.Write([]byte("HTTP/1.1 400 Bad Request\r\n\r\n"))
		c.(*net.TCPConn).CloseWrite()
		c.SetReadDeadline(time.Now().Add(time.Second))
		io.Copy(io.Discard, c)
	})
	res := run(t, &Runner{}, core.Check{Type: "tls", Target: addr})[0]
	if res.Status != StatusFail || !strings.Contains(res.Detail, "não fala TLS") {
		t.Errorf("res = %+v", res)
	}
}

func TestLoadCAFileRecusaChavePrivada(t *testing.T) {
	path := filepath.Join(t.TempDir(), "errado.pem")
	os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte("x")}), 0o600)
	if _, err := LoadCAFile(path); err == nil || !strings.Contains(err.Error(), "não é certificado") {
		t.Errorf("erro = %v", err)
	}
	vazio := filepath.Join(t.TempDir(), "vazio.pem")
	os.WriteFile(vazio, []byte("nada"), 0o600)
	if _, err := LoadCAFile(vazio); err == nil {
		t.Error("arquivo sem PEM deveria falhar")
	}
}

func TestHTTPFollowESemTLS(t *testing.T) {
	https := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			http.Redirect(w, r, "/home?sessao=abc", http.StatusFound)
			return
		}
		w.WriteHeader(200)
	}))
	defer https.Close()
	pool := x509.NewCertPool()
	pool.AddCert(https.Certificate())

	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/vai" {
			http.Redirect(w, r, https.URL+"/", http.StatusMovedPermanently)
			return
		}
		w.WriteHeader(200)
	}))
	defer plain.Close()

	res := run(t, &Runner{RootCAs: pool},
		core.Check{Type: "http", Target: plain.URL + "/vai", Follow: true},
		core.Check{Type: "http", Target: plain.URL + "/vai"},
		core.Check{Type: "http", Target: plain.URL + "/fica"},
	)

	seguiu := res[0]
	if seguiu.Status != StatusOK || seguiu.HTTPStatus != 200 || len(seguiu.Redirects) != 2 ||
		!strings.Contains(seguiu.Detail, "após 2 redirecionamento(s)") || strings.Contains(seguiu.Detail, "abc") {
		t.Errorf("follow = %+v", seguiu)
	}
	if seguiu.Cert == nil {
		t.Error("follow terminou em HTTPS e deveria trazer o certificado")
	}

	if res[1].Status != StatusOK || !strings.Contains(res[1].Detail, "redireciona para HTTPS") {
		t.Errorf("sem follow = %+v", res[1])
	}
	if res[2].Status != StatusWarn || !strings.Contains(res[2].Detail, "sem TLS") {
		t.Errorf("sem TLS = %+v", res[2])
	}
}

func TestNormalizeFollowECAFile(t *testing.T) {
	for _, c := range []struct {
		in   core.Check
		want string
	}{
		{core.Check{Type: "tcp", Target: "h:1", Follow: true}, "follow só se aplica a http"},
		{core.Check{Type: "postgres", Target: "db", CAFile: "ca.pem"}, "ca_file só se aplica"},
		{core.Check{Type: "redis", Target: "r", TLS: boolp(false), CAFile: "ca.pem"}, "ca_file só se aplica"},
	} {
		if _, err := Normalize(c.in, time.Second); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("Normalize(%+v) = %v, quero %q", c.in, err, c.want)
		}
	}
	for _, c := range []core.Check{
		{Type: "tls", Target: "h", CAFile: "ca.pem"},
		{Type: "http", Target: "https://h", CAFile: "ca.pem"},
		{Type: "servicebus", Target: "ns", CAFile: "ca.pem"},
	} {
		if _, err := Normalize(c, time.Second); err != nil {
			t.Errorf("Normalize(%+v): %v", c, err)
		}
	}
}

func TestReportVerboseMostraCadeia(t *testing.T) {
	h := novaHierarquia(t, nil)
	r := &Runner{RootCAs: h.pool, FetchIssuer: func(context.Context, string) (*x509.Certificate, error) { return h.inter.cert, nil }}
	results := run(t, r, core.Check{Type: "tls", Target: servidorTLS(t, h.folha)})

	var b strings.Builder
	WriteReport(&b, &Report{Origin: "x", Results: results}, true)
	for _, want := range []string{"cadeia enviada pelo servidor (1):", "0  site.exemplo.com  ← emitido por Intermediaria Teste", "FALTANDO no servidor"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("verbose não contém %q:\n%s", want, b.String())
		}
	}
}
