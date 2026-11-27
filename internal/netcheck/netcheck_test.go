package netcheck

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cadiguni/heimdall-devops-core/internal/core"
)

func mustSpec(t *testing.T, c core.Check) Spec {
	t.Helper()
	s, err := Normalize(c, 2*time.Second)
	if err != nil {
		t.Fatalf("Normalize(%+v): %v", c, err)
	}
	return s
}

func boolp(b bool) *bool { return &b }
func intp(i int) *int    { return &i }

func TestNormalizePadroes(t *testing.T) {
	cases := []struct {
		in       core.Check
		target   string
		tls      bool
		warnDays int
	}{
		{core.Check{Type: "postgres", Target: "db.exemplo.com"}, "db.exemplo.com:5432", false, 30},
		{core.Check{Type: "TLS", Target: "api.exemplo.com"}, "api.exemplo.com:443", true, 30},
		// Porta TLS padrão liga TLS sozinha.
		{core.Check{Type: "redis", Target: "cache.exemplo.com:6380"}, "cache.exemplo.com:6380", true, 30},
		{core.Check{Type: "redis", Target: "cache.exemplo.com"}, "cache.exemplo.com:6379", false, 30},
		{core.Check{Type: "redis", Target: "cache:7000", TLS: boolp(true)}, "cache:7000", true, 30},
		{core.Check{Type: "servicebus", Target: "ns.servicebus.windows.net"}, "ns.servicebus.windows.net:5671", true, 30},
		{core.Check{Type: "tcp", Target: "[::1]:22"}, "[::1]:22", false, 30},
		{core.Check{Type: "tls", Target: "x:8443", WarnDays: intp(10)}, "x:8443", true, 10},
		{core.Check{Type: "dns", Target: "api.exemplo.com."}, "api.exemplo.com", false, 30},
		// A query nunca aparece no relatório.
		{core.Check{Type: "http", Target: "https://api.exemplo.com/health?probe=1"}, "https://api.exemplo.com/health?…", false, 30},
	}
	for _, c := range cases {
		s := mustSpec(t, c.in)
		if s.Target != c.target || s.TLS != c.tls || s.WarnDays != c.warnDays {
			t.Errorf("%+v → target=%q tls=%v warn=%d", c.in, s.Target, s.TLS, s.WarnDays)
		}
	}
}

func TestNormalizeRecusa(t *testing.T) {
	cases := []struct {
		in   core.Check
		want string
	}{
		{core.Check{Type: "ftp", Target: "x"}, "desconhecido"},
		{core.Check{Target: "x"}, "falta o tipo"},
		{core.Check{Type: "tcp"}, "sem alvo"},
		{core.Check{Type: "tcp", Target: "host"}, "precisa da porta"},
		{core.Check{Type: "tcp", Target: "host:99999"}, "porta inválida"},
		{core.Check{Type: "tcp", Target: "::1"}, "colchetes"},
		{core.Check{Type: "postgres", Target: "postgres://db"}, "não URL"},
		{core.Check{Type: "http", Target: "api.exemplo.com"}, "URL completa"},
		{core.Check{Type: "postgres", Target: "db", TLS: boolp(true)}, "tls não se aplica"},
		{core.Check{Type: "servicebus", Target: "ns", TLS: boolp(false)}, "sempre usa TLS"},
		{core.Check{Type: "tcp", Target: "h:1", ExpectStatus: 200}, "só se aplica a http"},
		{core.Check{Type: "tcp", Target: "h:1", Timeout: "rápido"}, "timeout"},
		// Segredo não entra no perfil, nem por dentro da URL.
		{core.Check{Type: "http", Target: "https://u:senha@api.exemplo.com/"}, "usuário/senha"},
		{core.Check{Type: "http", Target: "https://fn.exemplo.com/api/x?code=abc"}, `parâmetro "code"`},
		{core.Check{Type: "http", Target: "https://st.exemplo.com/c/b?sv=1&SIG=abc"}, `"SIG"`},
	}
	for _, c := range cases {
		_, err := Normalize(c.in, time.Second)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("Normalize(%+v) = %v, quero erro com %q", c.in, err, c.want)
		}
	}
}

func TestParseFlag(t *testing.T) {
	c, err := ParseFlag("http=https://x.exemplo.com/a?b=c")
	if err != nil || c.Type != "http" || c.Target != "https://x.exemplo.com/a?b=c" {
		t.Errorf("ParseFlag = %+v, %v", c, err)
	}
	if _, err := ParseFlag("tls"); err == nil {
		t.Error("ParseFlag sem '=' deveria falhar")
	}
}

// certificado gera um certificado autoassinado para 127.0.0.1 com a validade
// pedida, e devolve também o pool que confia nele.
func certificado(t *testing.T, notAfter time.Time) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "teste-local"},
		Issuer:                pkix.Name{CommonName: "teste-local"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              notAfter,
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(leaf)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}, pool
}

// servidor aceita conexões e entrega cada uma ao handler. Com cert, fala TLS.
func servidor(t *testing.T, cert *tls.Certificate, handler func(net.Conn)) string {
	t.Helper()
	var ln net.Listener
	var err error
	if cert != nil {
		ln, err = tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{*cert}})
	} else {
		ln, err = net.Listen("tcp", "127.0.0.1:0")
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				handler(c)
			}()
		}
	}()
	return ln.Addr().String()
}

// responde lê n bytes do cliente e responde com reply.
func responde(n int, reply []byte) func(net.Conn) {
	return func(c net.Conn) {
		if n > 0 {
			io.ReadFull(c, make([]byte, n))
		}
		c.Write(reply)
	}
}

func run(t *testing.T, r *Runner, checks ...core.Check) []Result {
	t.Helper()
	specs := make([]Spec, len(checks))
	for i, c := range checks {
		specs[i] = mustSpec(t, c)
	}
	return r.Run(context.Background(), specs)
}

func TestProtocolos(t *testing.T) {
	prelogin := []byte{
		0x04, 0x01, 0x00, 0x1a, 0, 0, 1, 0,
		0x00, 0x00, 0x0b, 0x00, 0x06,
		0x01, 0x00, 0x11, 0x00, 0x01,
		0xff,
		16, 0, 0x10, 0x3e, 0, 0, // 16.0.4158
		0x03, // criptografia obrigatória
	}
	mysqlGreeting := append([]byte{14, 0, 0, 0, 0x0a}, []byte("8.0.36\x00abcdefgh")...)
	mysqlNegado := append([]byte{40, 0, 0, 0, 0xff, 0x6a, 0x04}, []byte("Host '10.1.2.3' is not allowed to connect")...)
	amqp10 := []byte("AMQP\x03\x01\x00\x00")

	cases := []struct {
		name    string
		kind    string
		handler func(net.Conn)
		status  Status
		detail  string
	}{
		{"postgres com TLS", "postgres", responde(8, []byte("S")), StatusOK, "aceita TLS"},
		{"postgres sem TLS", "postgres", responde(8, []byte("N")), StatusOK, "NÃO aceita TLS"},
		{"outro serviço na porta do postgres", "postgres", responde(8, []byte("HTTP/1.1 400")), StatusFail, "não como Postgres"},
		{"mysql", "mysql", responde(0, mysqlGreeting), StatusOK, "servidor 8.0.36"},
		{"mysql recusando a origem", "mysql", responde(0, mysqlNegado), StatusFail, "is not allowed"},
		{"sqlserver", "sqlserver", responde(26, prelogin), StatusOK, "versão 16.0.4158, criptografia obrigatória"},
		{"redis com senha", "redis", responde(6, []byte("-NOAUTH Authentication required.\r\n")), StatusOK, "exige autenticação"},
		{"redis aberto", "redis", responde(6, []byte("+PONG\r\n")), StatusOK, "sem pedir autenticação"},
		{"rabbitmq", "rabbitmq", responde(8, []byte{0x01, 0, 0, 0, 0, 0, 0x10}), StatusOK, "AMQP 0-9-1"},
		{"amqp de outra versão", "rabbitmq", responde(8, []byte("AMQP\x00\x01\x00\x00")), StatusWarn, "outra versão"},
		{"AMQP 1.0 na porta do rabbitmq", "rabbitmq", responde(8, amqp10), StatusWarn, "outra versão"},
		{"porta que aceita e fecha", "sqlserver", func(net.Conn) {}, StatusFail, "fechou sem responder"},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			addr := servidor(t, nil, c.handler)
			res := run(t, &Runner{}, core.Check{Type: c.kind, Target: addr, TLS: tlsOff(c.kind)})[0]
			if res.Status != c.status || !strings.Contains(res.Detail, c.detail) {
				t.Errorf("status=%s detail=%q, quero %s com %q", res.Status, res.Detail, c.status, c.detail)
			}
		})
	}
}

func tlsOff(kind string) *bool {
	if kind == "redis" || kind == "rabbitmq" {
		return boolp(false)
	}
	return nil
}

// Porta que aceita mas não responde: o protocolo é que denuncia, não o TCP.
func TestProtocoloSemResposta(t *testing.T) {
	addr := servidor(t, nil, func(c net.Conn) { time.Sleep(2 * time.Second) })
	spec := mustSpec(t, core.Check{Type: "postgres", Target: addr, Timeout: "300ms"})
	res := (&Runner{}).Run(context.Background(), []Spec{spec})[0]
	if res.Status != StatusFail || !strings.Contains(res.Detail, "não respondeu ao protocolo") {
		t.Errorf("res = %+v", res)
	}
}

func TestServiceBusSobreTLS(t *testing.T) {
	cert, pool := certificado(t, time.Now().Add(200*24*time.Hour))
	addr := servidor(t, &cert, responde(8, []byte("AMQP\x03\x01\x00\x00")))

	res := run(t, &Runner{RootCAs: pool}, core.Check{Type: "servicebus", Target: addr})[0]
	if res.Status != StatusOK || !strings.Contains(res.Detail, "AMQP 1.0") || res.Cert == nil || !res.Cert.Verified {
		t.Errorf("res = %+v cert=%+v", res, res.Cert)
	}

	// Sem confiar na raiz, o handshake é recusado com o motivo.
	res = run(t, &Runner{}, core.Check{Type: "servicebus", Target: addr})[0]
	if res.Status != StatusFail || !strings.Contains(res.Detail, "autoassinado") {
		t.Errorf("sem raiz: %+v", res)
	}
}

func TestTLSValidadeEVerificacao(t *testing.T) {
	longe, pool := certificado(t, time.Now().Add(200*24*time.Hour))
	perto, poolPerto := certificado(t, time.Now().Add(10*24*time.Hour))

	ok := run(t, &Runner{RootCAs: pool}, core.Check{Type: "tls", Target: servidor(t, nil, tlsHandshake(longe))})[0]
	if ok.Status != StatusOK || ok.Cert == nil || ok.Cert.DaysLeft < 190 {
		t.Errorf("ok = %+v", ok)
	}

	aviso := run(t, &Runner{RootCAs: poolPerto}, core.Check{Type: "tls", Target: servidor(t, nil, tlsHandshake(perto))})[0]
	if aviso.Status != StatusWarn || !strings.Contains(aviso.Detail, "menos de 30 dias") {
		t.Errorf("aviso = %+v", aviso)
	}

	// Não confiável ainda mostra a validade: é o que quem investiga precisa.
	falha := run(t, &Runner{}, core.Check{Type: "tls", Target: servidor(t, nil, tlsHandshake(longe))})[0]
	if falha.Status != StatusFail || !strings.Contains(falha.Detail, "autoassinado") || falha.Cert == nil || falha.Cert.DaysLeft < 190 {
		t.Errorf("falha = %+v", falha)
	}

	vencido := run(t, &Runner{RootCAs: pool, Now: func() time.Time { return time.Now().Add(400 * 24 * time.Hour) }},
		core.Check{Type: "tls", Target: servidor(t, nil, tlsHandshake(longe))})[0]
	if vencido.Status != StatusFail || !strings.Contains(vencido.Detail, "VENCIDO") {
		t.Errorf("vencido = %+v", vencido)
	}
}

func tlsHandshake(cert tls.Certificate) func(net.Conn) {
	return func(c net.Conn) {
		s := tls.Server(c, &tls.Config{Certificates: []tls.Certificate{cert}})
		s.Handshake()
		s.Close()
	}
}

func TestHTTP(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) })
	mux.HandleFunc("/boom", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) })
	mux.HandleFunc("/login", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(401) })
	mux.HandleFunc("/redir", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://login.exemplo.com/entrar?token=segredo", http.StatusFound)
	})
	srv := httptest.NewTLSServer(mux)
	defer srv.Close()
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	r := &Runner{RootCAs: pool}

	res := run(t, r,
		core.Check{Type: "http", Target: srv.URL + "/health", ExpectStatus: 200},
		core.Check{Type: "http", Target: srv.URL + "/boom"},
		core.Check{Type: "http", Target: srv.URL + "/login"},
		core.Check{Type: "http", Target: srv.URL + "/redir"},
		core.Check{Type: "http", Target: srv.URL + "/redir", ExpectStatus: 200},
	)

	want := []struct {
		status Status
		detail string
	}{
		{StatusOK, "HTTP 200"},
		{StatusFail, "HTTP 503"},
		{StatusWarn, "recusou"},
		{StatusOK, "HTTP 302 → https://login.exemplo.com/entrar?…"},
		{StatusFail, "esperado 200"},
	}
	for i, w := range want {
		if res[i].Status != w.status || !strings.Contains(res[i].Detail, w.detail) {
			t.Errorf("%d: status=%s detail=%q, quero %s com %q", i, res[i].Status, res[i].Detail, w.status, w.detail)
		}
		if strings.Contains(res[i].Detail, "segredo") {
			t.Errorf("%d: query do Location vazou no relatório: %q", i, res[i].Detail)
		}
	}

	// Sem confiar no certificado do servidor de teste, o HTTPS falha com motivo.
	semRaiz := run(t, &Runner{}, core.Check{Type: "http", Target: srv.URL + "/health"})[0]
	if semRaiz.Status != StatusFail || !strings.Contains(semRaiz.Detail, "HTTPS recusado") {
		t.Errorf("sem raiz: %+v", semRaiz)
	}
}

func TestTCPEDNS(t *testing.T) {
	addr := servidor(t, nil, func(net.Conn) {})

	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	fechada := ln.Addr().String()
	ln.Close()

	res := run(t, &Runner{},
		core.Check{Type: "tcp", Target: addr},
		core.Check{Type: "tcp", Target: fechada},
		core.Check{Type: "dns", Target: "localhost"},
	)

	if res[0].Status != StatusOK || !strings.Contains(res[0].Detail, "porta aberta") {
		t.Errorf("aberta = %+v", res[0])
	}
	if res[1].Status != StatusFail {
		t.Errorf("fechada = %+v", res[1])
	}
	if res[2].Status != StatusOK || !strings.Contains(res[2].Detail, "IP privado") {
		t.Errorf("dns = %+v", res[2])
	}
}

// O relatório segue a ordem do perfil, não a de término.
func TestRunPreservaOrdemEParalelo(t *testing.T) {
	lento := servidor(t, nil, func(c net.Conn) { time.Sleep(300 * time.Millisecond); c.Write([]byte("S")) })
	rapido := servidor(t, nil, responde(8, []byte("S")))

	start := time.Now()
	res := run(t, &Runner{},
		core.Check{Type: "postgres", Target: lento},
		core.Check{Type: "postgres", Target: lento},
		core.Check{Type: "postgres", Target: rapido},
	)
	if time.Since(start) > 550*time.Millisecond {
		t.Errorf("levou %s: não rodou em paralelo", time.Since(start))
	}
	if res[0].Spec.Target != lento || res[2].Spec.Target != rapido {
		t.Errorf("ordem trocada: %s, %s", res[0].Spec.Target, res[2].Spec.Target)
	}
}

func TestReportTextoEJSON(t *testing.T) {
	r := &Report{Profile: "cliente-prod", Origin: "agente-01", Results: []Result{
		{Spec: Spec{Kind: KindDNS, Target: "api.exemplo.com"}, Status: StatusOK, Detail: "10.0.0.1 — IP privado"},
		{Spec: Spec{Kind: KindTCP, Name: "rdp", Target: "10.0.0.5:3389"}, Status: StatusFail, LatencyMS: 5000, Detail: "sem resposta"},
	}}

	var b strings.Builder
	if err := WriteReport(&b, r, false); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Perfil: cliente-prod", "Origem: agente-01", "FALHA", "rdp (10.0.0.5:3389)", "Resumo: 1 ok, 0 aviso(s), 1 falha(s)"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("texto não contém %q:\n%s", want, b.String())
		}
	}

	raw, _ := json.Marshal(r)
	if !strings.Contains(string(raw), `"status":"fail"`) || !strings.Contains(string(raw), `"type":"tcp"`) {
		t.Errorf("json = %s", raw)
	}
}
