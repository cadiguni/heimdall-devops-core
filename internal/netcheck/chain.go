package netcheck

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

// Problemas de certificado. Identificadores estáveis do JSON; a frase em
// português sai em CertInfo.VerifyError.
const (
	ProblemExpired             = "expired"
	ProblemNotYetValid         = "not-yet-valid"
	ProblemExpiredIntermediate = "expired-intermediate"
	ProblemSelfSigned          = "self-signed"
	ProblemMissingIntermediate = "missing-intermediate"
	ProblemUnknownAuthority    = "unknown-authority"
	ProblemHostnameMismatch    = "hostname-mismatch"
	ProblemLegacyTLS           = "legacy-tls"
)

// CertInfo resume o certificado do servidor e a cadeia que ele enviou. Só
// dado público: o certificado é entregue a qualquer um que conecte.
type CertInfo struct {
	Subject    string    `json:"subject"`
	Issuer     string    `json:"issuer"`
	Names      []string  `json:"names,omitempty"`
	NotAfter   time.Time `json:"not_after"`
	DaysLeft   int       `json:"days_left"`
	TLSVersion string    `json:"tls_version,omitempty"`

	Verified    bool     `json:"verified"`
	Problems    []string `json:"problems,omitempty"`
	VerifyError string   `json:"verify_error,omitempty"`

	// Chain é a cadeia como o servidor enviou, na ordem recebida. É o que
	// mostra um intermediário faltando ou vencido.
	Chain []ChainCert `json:"chain"`

	// FetchedIntermediate é o intermediário que o servidor deveria enviar e
	// não enviou, baixado do endereço que o próprio certificado declara
	// (AIA). Só aparece no diagnóstico de cadeia incompleta.
	FetchedIntermediate string `json:"fetched_intermediate,omitempty"`
}

// ChainCert é um certificado da cadeia enviada.
type ChainCert struct {
	Subject    string    `json:"subject"`
	Issuer     string    `json:"issuer"`
	NotAfter   time.Time `json:"not_after"`
	DaysLeft   int       `json:"days_left"`
	SelfSigned bool      `json:"self_signed,omitempty"`
}

func cn(name string, fallback []string) string {
	if name != "" {
		return name
	}
	if len(fallback) > 0 {
		return fallback[0]
	}
	return "(sem nome)"
}

func daysLeft(t, now time.Time) int {
	return int(t.Sub(now).Hours() / 24)
}

// selfSigned confere a assinatura direto, e não por CheckSignatureFrom: este
// exige que o emissor seja CA, e o autoassinado típico de servidor é
// CA:FALSE (verificado contra self-signed.badssl.com).
func selfSigned(c *x509.Certificate) bool {
	return bytes.Equal(c.RawIssuer, c.RawSubject) &&
		c.CheckSignature(c.SignatureAlgorithm, c.RawTBSCertificate, c.Signature) == nil
}

// analyzeChain verifica a cadeia que o servidor enviou e, quando não fecha,
// diz por quê.
//
// A cadeia e o nome são verificados separadamente: o x509 do Go para no
// primeiro erro, e um certificado pode ter os dois problemas — quem corrige
// um e roda de novo não deveria descobrir o outro só depois.
func (r *Runner) analyzeChain(ctx context.Context, certs []*x509.Certificate, host string, roots *x509.CertPool, version uint16) *CertInfo {
	if len(certs) == 0 {
		return nil
	}
	now := r.now()
	leaf := certs[0]

	info := &CertInfo{
		Subject:  cn(leaf.Subject.CommonName, leaf.DNSNames),
		Issuer:   cn(leaf.Issuer.CommonName, nil),
		NotAfter: leaf.NotAfter,
		DaysLeft: daysLeft(leaf.NotAfter, now),
	}
	if version != 0 {
		info.TLSVersion = tls.VersionName(version)
	}
	info.Names = leaf.DNSNames
	if len(info.Names) > 10 {
		info.Names = info.Names[:10]
	}
	for _, c := range certs {
		info.Chain = append(info.Chain, ChainCert{
			Subject:    cn(c.Subject.CommonName, c.DNSNames),
			Issuer:     cn(c.Issuer.CommonName, nil),
			NotAfter:   c.NotAfter,
			DaysLeft:   daysLeft(c.NotAfter, now),
			SelfSigned: selfSigned(c),
		})
	}

	var reasons []string
	add := func(problem, reason string) {
		info.Problems = append(info.Problems, problem)
		reasons = append(reasons, reason)
	}

	switch {
	case now.After(leaf.NotAfter):
		add(ProblemExpired, fmt.Sprintf("certificado VENCIDO em %s", leaf.NotAfter.Format("2006-01-02")))
	case now.Before(leaf.NotBefore):
		add(ProblemNotYetValid, fmt.Sprintf("certificado só vale a partir de %s (relógio do servidor ou emissão adiantada)", leaf.NotBefore.Format("2006-01-02")))
	}
	for _, c := range certs[1:] {
		if now.After(c.NotAfter) {
			add(ProblemExpiredIntermediate, fmt.Sprintf("o intermediário %q enviado pelo servidor venceu em %s", cn(c.Subject.CommonName, nil), c.NotAfter.Format("2006-01-02")))
		}
	}

	inter := x509.NewCertPool()
	for _, c := range certs[1:] {
		inter.AddCert(c)
	}
	opts := x509.VerifyOptions{Roots: roots, Intermediates: inter, CurrentTime: now}
	_, chainErr := leaf.Verify(opts)

	var unknown x509.UnknownAuthorityError
	if chainErr != nil && errors.As(chainErr, &unknown) {
		switch {
		case len(certs) == 1 && selfSigned(leaf):
			add(ProblemSelfSigned, "certificado autoassinado: nenhuma autoridade o emitiu")
		default:
			if fetched := r.completeViaAIA(ctx, certs, inter, opts); fetched != "" {
				info.FetchedIntermediate = fetched
				add(ProblemMissingIntermediate, fmt.Sprintf(
					"cadeia incompleta: o servidor não envia o intermediário %q. Navegador costuma abrir "+
						"(busca sozinho), mas curl, Java, .NET e agentes de pipeline falham. "+
						"Configure no servidor a cadeia completa (fullchain)", fetched))
			} else {
				add(ProblemUnknownAuthority, fmt.Sprintf(
					"emitido por %q, que não está entre as raízes confiáveis desta máquina: "+
						"CA interna (use ca_file com o certificado dela) ou raiz ausente",
					cn(certs[len(certs)-1].Issuer.CommonName, nil)))
			}
		}
	} else if chainErr != nil && len(info.Problems) == 0 {
		// Vencimento já foi dito acima com data; aqui só o que sobra.
		reasons = append(reasons, chainErr.Error())
	}

	if err := leaf.VerifyHostname(host); err != nil {
		names := strings.Join(info.Names, ", ")
		if names == "" {
			names = "nenhum nome alternativo"
		}
		add(ProblemHostnameMismatch, fmt.Sprintf("o certificado não vale para %q (vale para: %s)", host, names))
	}

	if version != 0 && version < tls.VersionTLS12 {
		add(ProblemLegacyTLS, fmt.Sprintf("o servidor negociou %s, obsoleto: clientes atuais recusam", tls.VersionName(version)))
	}

	info.Verified = chainErr == nil && !hasProblem(info, ProblemHostnameMismatch)
	info.VerifyError = strings.Join(reasons, "; ")
	return info
}

func hasProblem(info *CertInfo, p string) bool {
	for _, q := range info.Problems {
		if q == p {
			return true
		}
	}
	return false
}

// completeViaAIA tenta fechar a cadeia baixando os intermediários pelo
// endereço que cada certificado declara (Authority Information Access), como
// um navegador faz. Se fecha, o problema é do servidor, que não os envia; se
// não fecha, a raiz é que não é confiável. Devolve o nome do primeiro
// intermediário baixado, ou vazio.
func (r *Runner) completeViaAIA(ctx context.Context, certs []*x509.Certificate, inter *x509.CertPool, opts x509.VerifyOptions) string {
	fetch := r.FetchIssuer
	if fetch == nil {
		fetch = fetchIssuer
	}

	cur := certs[len(certs)-1]
	first := ""
	for hop := 0; hop < 3; hop++ {
		if len(cur.IssuingCertificateURL) == 0 || selfSigned(cur) {
			return ""
		}
		issuer, err := fetch(ctx, cur.IssuingCertificateURL[0])
		if err != nil || cur.CheckSignatureFrom(issuer) != nil {
			return ""
		}
		if first == "" {
			first = cn(issuer.Subject.CommonName, nil)
		}
		inter.AddCert(issuer)
		opts.Intermediates = inter
		if _, err := certs[0].Verify(opts); err == nil {
			return first
		}
		cur = issuer
	}
	return ""
}

// fetchIssuer baixa um certificado de emissor (DER ou PEM) com prazo curto.
func fetchIssuer(ctx context.Context, url string) (*x509.Certificate, error) {
	if !strings.HasPrefix(url, "http://") && !strings.HasPrefix(url, "https://") {
		return nil, fmt.Errorf("AIA fora de http: %s", url)
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "heimdall-netcheck")
	resp, err := (&http.Client{Transport: &http.Transport{Proxy: http.ProxyFromEnvironment}}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("AIA respondeu %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if err != nil {
		return nil, err
	}
	if block, _ := pem.Decode(raw); block != nil {
		raw = block.Bytes
	}
	return x509.ParseCertificate(raw)
}

// judgeCert dá o veredito de um certificado e a frase do relatório.
func judgeCert(info *CertInfo, warnDays int) (Status, string) {
	if info == nil {
		return StatusFail, "servidor não apresentou certificado"
	}

	when := fmt.Sprintf("vence em %s (%d dias)", info.NotAfter.Format("2006-01-02"), info.DaysLeft)
	who := fmt.Sprintf("%s · emissor %s", info.Subject, info.Issuer)
	if info.TLSVersion != "" {
		who += " · " + info.TLSVersion
	}

	switch {
	case !info.Verified || hasProblem(info, ProblemExpired):
		return StatusFail, info.VerifyError + " · " + who
	case hasProblem(info, ProblemLegacyTLS):
		return StatusWarn, info.VerifyError + " · " + when + " · " + who
	case info.DaysLeft < warnDays:
		return StatusWarn, fmt.Sprintf("%s — menos de %d dias · %s", when, warnDays, who)
	default:
		return StatusOK, when + " · " + who
	}
}

// LoadCAFile lê um arquivo PEM com uma ou mais CAs e devolve as raízes do
// sistema acrescidas delas. Acrescidas, não substituídas: o mesmo perfil
// testa o site interno e o público.
func LoadCAFile(path string) (*x509.CertPool, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("ca_file: %w", err)
	}
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}

	n := 0
	for {
		var block *pem.Block
		block, raw = pem.Decode(raw)
		if block == nil {
			break
		}
		if block.Type != "CERTIFICATE" {
			// Chave privada no lugar do certificado é engano, e não deve nem
			// ser lida.
			return nil, fmt.Errorf("ca_file %s: bloco %q não é certificado (só o certificado público da CA vai aqui)", path, block.Type)
		}
		c, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("ca_file %s: %w", path, err)
		}
		pool.AddCert(c)
		n++
	}
	if n == 0 {
		return nil, fmt.Errorf("ca_file %s: nenhum certificado PEM encontrado", path)
	}
	return pool, nil
}
