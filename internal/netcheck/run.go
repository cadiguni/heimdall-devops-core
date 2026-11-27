package netcheck

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Status é o veredito de uma checagem. Identificador estável do JSON.
type Status string

const (
	StatusOK   Status = "ok"
	StatusWarn Status = "warn"
	StatusFail Status = "fail"
)

// Result é o resultado de uma checagem.
type Result struct {
	Spec   Spec   `json:"check"`
	Status Status `json:"status"`

	Latency   time.Duration `json:"-"`
	LatencyMS int64         `json:"latency_ms"`

	// Detail é a frase que explica o veredito.
	Detail string `json:"detail"`

	Addresses  []string  `json:"addresses,omitempty"`
	HTTPStatus int       `json:"http_status,omitempty"`
	Cert       *CertInfo `json:"certificate,omitempty"`

	// Redirects é o caminho percorrido pelo http com follow, ou o único
	// Location quando não segue. Sem query.
	Redirects []string `json:"redirects,omitempty"`
}

// Runner executa checagens em paralelo.
type Runner struct {
	// Concurrency limita as checagens simultâneas. Zero usa 16.
	Concurrency int

	// RootCAs substitui as raízes do sistema. Nil usa as do sistema — o
	// teste injeta a raiz do servidor local.
	RootCAs *x509.CertPool

	// Now é o relógio, trocável no teste.
	Now func() time.Time

	// Resolver é o resolvedor de DNS. Nil usa o padrão do sistema.
	Resolver *net.Resolver

	// FetchIssuer baixa o certificado do emissor pelo AIA. Nil usa HTTP de
	// verdade; o teste troca.
	FetchIssuer func(ctx context.Context, url string) (*x509.Certificate, error)
}

// roots são as raízes de uma checagem: as do ca_file dela, senão as do
// Runner, senão (nil) as do sistema.
func (r *Runner) roots(spec Spec) *x509.CertPool {
	if spec.Roots != nil {
		return spec.Roots
	}
	return r.RootCAs
}

// Run executa as checagens e devolve os resultados na ordem recebida, não na
// ordem em que terminaram: quem lê compara o relatório com o perfil.
func (r *Runner) Run(ctx context.Context, specs []Spec) []Result {
	limit := r.Concurrency
	if limit <= 0 {
		limit = 16
	}

	results := make([]Result, len(specs))
	sem := make(chan struct{}, limit)
	var wg sync.WaitGroup

	for i, spec := range specs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			results[i] = r.runOne(ctx, spec)
		}()
	}
	wg.Wait()
	return results
}

func (r *Runner) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *Runner) resolver() *net.Resolver {
	if r.Resolver != nil {
		return r.Resolver
	}
	return net.DefaultResolver
}

func (r *Runner) runOne(parent context.Context, spec Spec) Result {
	ctx, cancel := context.WithTimeout(parent, spec.Timeout)
	defer cancel()

	start := time.Now()
	var res Result
	switch spec.Kind {
	case KindDNS:
		res = r.checkDNS(ctx, spec)
	case KindTCP:
		res = r.checkTCP(ctx, spec)
	case KindTLS:
		res = r.checkTLS(ctx, spec)
	case KindHTTP:
		res = r.checkHTTP(ctx, spec)
	default:
		res = r.checkProtocol(ctx, spec)
	}
	res.Spec = spec
	if res.Latency == 0 {
		res.Latency = time.Since(start)
	}
	res.LatencyMS = res.Latency.Milliseconds()
	return res
}

func fail(detail string) Result { return Result{Status: StatusFail, Detail: detail} }

func (r *Runner) checkDNS(ctx context.Context, spec Spec) Result {
	addrs, err := r.resolver().LookupHost(ctx, spec.Host)
	if err != nil {
		return fail(describeErr(err, spec.Timeout))
	}

	res := Result{Status: StatusOK, Addresses: addrs}
	shown := addrs
	if len(shown) > 6 {
		shown = shown[:6]
	}
	res.Detail = strings.Join(shown, ", ")
	if len(addrs) > len(shown) {
		res.Detail += fmt.Sprintf(" (+%d)", len(addrs)-len(shown))
	}
	if allPrivate(addrs) {
		// Private endpoint, VPN ou rede interna: só resolve assim de dentro
		// da rede certa, e é o primeiro suspeito quando outra máquina falha.
		res.Detail += " — IP privado"
	}
	return res
}

func allPrivate(addrs []string) bool {
	if len(addrs) == 0 {
		return false
	}
	for _, a := range addrs {
		ip, err := netip.ParseAddr(a)
		if err != nil || !(ip.IsPrivate() || ip.IsLoopback()) {
			return false
		}
	}
	return true
}

func (r *Runner) dialTCP(ctx context.Context, spec Spec) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, "tcp", spec.Address())
}

func (r *Runner) checkTCP(ctx context.Context, spec Spec) Result {
	start := time.Now()
	conn, err := r.dialTCP(ctx, spec)
	if err != nil {
		return fail(describeErr(err, spec.Timeout))
	}
	latency := time.Since(start)
	conn.Close()
	return Result{Status: StatusOK, Latency: latency, Detail: "porta aberta: " + remoteIP(conn)}
}

func remoteIP(conn net.Conn) string {
	if a, ok := conn.RemoteAddr().(*net.TCPAddr); ok {
		return a.IP.String()
	}
	return conn.RemoteAddr().String()
}

// checkTLS faz o handshake sem verificar e verifica depois, à mão. Assim um
// certificado inválido ainda mostra a cadeia, a validade e o motivo — que é
// exatamente o que quem investiga precisa ver.
func (r *Runner) checkTLS(ctx context.Context, spec Spec) Result {
	start := time.Now()
	raw, err := r.dialTCP(ctx, spec)
	if err != nil {
		return fail(describeErr(err, spec.Timeout))
	}
	defer raw.Close()

	conn := tls.Client(raw, &tls.Config{
		// IP também serve: o Go usa para verificar e não manda como SNI.
		ServerName:         spec.Host,
		InsecureSkipVerify: true, // verificado em analyzeChain, com o motivo
		// Aceitar TLS antigo aqui é de propósito: a pergunta é "o que o
		// servidor fala", e um servidor só com TLS 1.0 merece um aviso com o
		// nome do problema, não um erro de handshake genérico.
		MinVersion: tls.VersionTLS10,
	})
	if err := conn.HandshakeContext(ctx); err != nil {
		return fail(describeErr(err, spec.Timeout))
	}
	latency := time.Since(start)

	state := conn.ConnectionState()
	info := r.analyzeChain(ctx, state.PeerCertificates, spec.Host, r.roots(spec), state.Version)
	res := Result{Latency: latency, Cert: info}
	res.Status, res.Detail = judgeCert(info, spec.WarnDays)
	return res
}

func describeCertErr(err error) string {
	var host x509.HostnameError
	var unknown x509.UnknownAuthorityError
	var invalid x509.CertificateInvalidError
	switch {
	case errors.As(err, &host):
		return "o nome não bate com o certificado (" + err.Error() + ")"
	case errors.As(err, &unknown):
		return "emitido por autoridade desconhecida (autoassinado, CA interna ou cadeia incompleta)"
	case errors.As(err, &invalid) && invalid.Reason == x509.Expired:
		return "fora do período de validade"
	default:
		return err.Error()
	}
}

func (r *Runner) checkHTTP(ctx context.Context, spec Spec) Result {
	var hops []string
	transport := &http.Transport{
		Proxy:             http.ProxyFromEnvironment,
		TLSClientConfig:   &tls.Config{RootCAs: r.roots(spec)},
		DisableKeepAlives: true,
	}
	client := &http.Client{
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			// Sem follow, redirecionamento não é seguido: um health check que
			// redireciona para a página de login "funciona" e não prova nada.
			if !spec.Follow {
				return http.ErrUseLastResponse
			}
			if len(via) >= 10 {
				return fmt.Errorf("mais de 10 redirecionamentos (laço?)")
			}
			hops = append(hops, withoutQuery(req.URL.String()))
			return nil
		},
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, spec.url, nil)
	if err != nil {
		return fail(err.Error())
	}
	req.Header.Set("User-Agent", "heimdall-netcheck")

	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		res := fail(describeErr(err, spec.Timeout))
		var certErr *tls.CertificateVerificationError
		if errors.As(err, &certErr) && len(certErr.UnverifiedCertificates) > 0 {
			// O erro do Go diz só "não confiável"; a mesma análise do tls diz
			// por quê.
			host := spec.Host
			if len(hops) > 0 {
				if u, perr := url.Parse(hops[len(hops)-1]); perr == nil {
					host = u.Hostname()
				}
			}
			res.Cert = r.analyzeChain(ctx, certErr.UnverifiedCertificates, host, r.roots(spec), 0)
			if res.Cert != nil && res.Cert.VerifyError != "" {
				res.Detail = "HTTPS recusado: " + res.Cert.VerifyError
			}
		}
		res.Redirects = hops
		if len(hops) > 0 {
			res.Detail += " (depois de " + strings.Join(hops, " → ") + ")"
		}
		return res
	}
	latency := time.Since(start)
	io.Copy(io.Discard, io.LimitReader(resp.Body, 64*1024))
	resp.Body.Close()

	res := Result{Latency: latency, HTTPStatus: resp.StatusCode, Redirects: hops}
	res.Detail = fmt.Sprintf("HTTP %d", resp.StatusCode)
	if len(hops) > 0 {
		res.Detail += fmt.Sprintf(" após %d redirecionamento(s): %s → %s", len(hops),
			spec.Target, strings.Join(hops, " → "))
	}

	location := ""
	if loc := resp.Header.Get("Location"); loc != "" && resp.StatusCode >= 300 && resp.StatusCode < 400 {
		if u, err := resp.Request.URL.Parse(loc); err == nil {
			location = u.String()
		} else {
			location = loc
		}
		res.Detail += " → " + withoutQuery(location)
		res.Redirects = append(res.Redirects, withoutQuery(location))
	}

	switch {
	case spec.ExpectStatus != 0 && resp.StatusCode != spec.ExpectStatus:
		res.Status = StatusFail
		res.Detail += fmt.Sprintf(" (esperado %d)", spec.ExpectStatus)
	case spec.ExpectStatus != 0:
		res.Status = StatusOK
	case resp.StatusCode >= 500:
		res.Status = StatusFail
		res.Detail += " — o servidor respondeu com erro"
	case resp.StatusCode >= 400:
		// O servidor está de pé, mas a URL não é a de um health check.
		res.Status = StatusWarn
		res.Detail += " — no ar, mas recusou a requisição"
	default:
		res.Status = StatusOK
	}

	// URL http:// que termina sem TLS: o site está no ar, mas sem HTTPS ou
	// sem redirecionar para ele. Com expect_status, quem escreveu já disse o
	// que queria, então não há aviso.
	final := resp.Request.URL
	if spec.ExpectStatus == 0 && final.Scheme == "http" {
		switch {
		case strings.HasPrefix(location, "https://"):
			res.Detail += " (redireciona para HTTPS)"
		case res.Status == StatusOK:
			res.Status = StatusWarn
			res.Detail += " — responde sem TLS e não redireciona para HTTPS"
		}
	}

	if resp.TLS != nil {
		res.Cert = r.analyzeChain(ctx, resp.TLS.PeerCertificates, final.Hostname(), r.roots(spec), resp.TLS.Version)
		if res.Cert != nil {
			res.Detail += fmt.Sprintf(" · %s, certificado vence em %d dias", res.Cert.TLSVersion, res.Cert.DaysLeft)
			if res.Status == StatusOK && res.Cert.DaysLeft < spec.WarnDays {
				res.Status = StatusWarn
				res.Detail += fmt.Sprintf(" (menos de %d)", spec.WarnDays)
			}
		}
	}
	return res
}

func withoutQuery(loc string) string {
	u, err := url.Parse(loc)
	if err != nil {
		return "(Location ilegível)"
	}
	if u.RawQuery != "" {
		u.RawQuery = ""
		return u.String() + "?…"
	}
	return u.String()
}

// describeErr traduz o erro de rede no que ele costuma significar. A
// diferença entre "recusado" e "sem resposta" é a pista mais útil do
// relatório: um diz que o host está lá e nada escuta, o outro aponta firewall.
func describeErr(err error, timeout time.Duration) string {
	var dnsErr *net.DNSError
	var certErr *tls.CertificateVerificationError
	switch {
	case errors.As(err, &dnsErr) && dnsErr.IsNotFound:
		return fmt.Sprintf("o nome %q não resolve (DNS sem registro)", dnsErr.Name)
	case errors.As(err, &dnsErr) && dnsErr.IsTimeout:
		return "o servidor DNS não respondeu"
	case errors.As(err, &certErr):
		return "certificado não confiável: " + describeCertErr(certErr.Err)
	case errors.As(err, new(tls.RecordHeaderError)):
		return "a porta responde, mas não fala TLS (HTTP puro na porta do HTTPS, ou outro serviço)"
	case strings.Contains(err.Error(), "protocol version not supported"):
		return "o servidor só aceita TLS antigo (1.0/1.1), que clientes atuais recusam"
	case errors.Is(err, syscall.ECONNREFUSED), isPlatformRefused(err):
		return "conexão recusada: o host respondeu, mas nada escuta nessa porta"
	case errors.Is(err, syscall.EHOSTUNREACH), errors.Is(err, syscall.ENETUNREACH), isPlatformUnreachable(err):
		return "rede inalcançável a partir desta máquina (rota, VPN ou peering)"
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, os.ErrDeadlineExceeded), isTimeout(err):
		return fmt.Sprintf("sem resposta em %s: firewall/NSG descartando o pacote, ou host fora do ar", timeout)
	case isConnClosed(err):
		return "o servidor fechou a conexão sem responder"
	default:
		return err.Error()
	}
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// isConnClosed reconhece o servidor que fechou a conexão sem responder: EOF
// limpo, ou reset/abort quando ele fecha com dados nossos ainda não lidos —
// que é o que o Windows reporta no lugar do EOF.
func isConnClosed(err error) bool {
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ECONNABORTED) ||
		isPlatformClosed(err)
}
