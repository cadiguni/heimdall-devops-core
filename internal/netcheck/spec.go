// Package netcheck testa, em paralelo, se um ambiente é alcançável a partir
// da máquina onde o heimdall roda: DNS, porta TCP, handshake e validade de
// certificado TLS, resposta HTTP, e o começo do protocolo de bancos e filas.
//
// Nenhuma checagem autentica. As de banco e fila falam só o suficiente do
// protocolo para provar que é o serviço certo respondendo na porta — uma porta
// aberta pode ser um balanceador, um proxy ou outro serviço qualquer.
package netcheck

import (
	"crypto/x509"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/cadiguni/heimdall-devops-core/internal/core"
)

// Kind é o tipo da checagem. É o identificador estável que vai no JSON.
type Kind string

const (
	KindDNS        Kind = "dns"
	KindTCP        Kind = "tcp"
	KindTLS        Kind = "tls"
	KindHTTP       Kind = "http"
	KindPostgres   Kind = "postgres"
	KindMySQL      Kind = "mysql"
	KindSQLServer  Kind = "sqlserver"
	KindRedis      Kind = "redis"
	KindRabbitMQ   Kind = "rabbitmq"
	KindServiceBus Kind = "servicebus"
)

type kindInfo struct {
	// port é a porta padrão; zero quando o alvo precisa dizer a porta (tcp)
	// ou não tem porta (dns, http).
	port int

	// tlsPort é a porta padrão com TLS, nos tipos em que TLS é opcional. Se o
	// alvo usa essa porta e o perfil não disse nada, TLS é ligado.
	tlsPort int

	tlsOptional bool
	tlsForced   bool
	hasPort     bool
}

var kinds = map[Kind]kindInfo{
	KindDNS:        {},
	KindHTTP:       {},
	KindTCP:        {hasPort: true},
	KindTLS:        {hasPort: true, port: 443},
	KindPostgres:   {hasPort: true, port: 5432},
	KindMySQL:      {hasPort: true, port: 3306},
	KindSQLServer:  {hasPort: true, port: 1433},
	KindRedis:      {hasPort: true, port: 6379, tlsPort: 6380, tlsOptional: true},
	KindRabbitMQ:   {hasPort: true, port: 5672, tlsPort: 5671, tlsOptional: true},
	KindServiceBus: {hasPort: true, port: 5671, tlsForced: true},
}

// KindNames lista os tipos conhecidos, para mensagem de erro e help.
func KindNames() []string {
	return []string{"dns", "tcp", "tls", "http", "postgres", "mysql", "sqlserver", "redis", "rabbitmq", "servicebus"}
}

// DefaultWarnDays é a antecedência padrão do aviso de certificado vencendo.
const DefaultWarnDays = 30

// Spec é uma checagem validada e com os padrões aplicados.
type Spec struct {
	Name   string `json:"name,omitempty"`
	Kind   Kind   `json:"type"`
	Target string `json:"target"`
	TLS    bool   `json:"tls,omitempty"`

	ExpectStatus int `json:"expect_status,omitempty"`
	WarnDays     int `json:"warn_days"`

	// Follow segue redirecionamentos no http, como o curl -L.
	Follow bool `json:"follow,omitempty"`

	// CAFile é o PEM da CA extra em que esta checagem confia (CA interna de
	// cliente). Roots é o pool já carregado, preenchido por quem lê arquivo.
	CAFile string         `json:"ca_file,omitempty"`
	Roots  *x509.CertPool `json:"-"`

	Host string `json:"-"`
	Port int    `json:"-"`

	// url é o endereço completo do http, com query. Target é a versão sem
	// query, que é a que aparece no relatório.
	url string

	Timeout time.Duration `json:"-"`
}

// Address é host:porta.
func (s Spec) Address() string {
	return net.JoinHostPort(s.Host, strconv.Itoa(s.Port))
}

// Normalize valida uma checagem do perfil e aplica os padrões.
func Normalize(c core.Check, defaultTimeout time.Duration) (Spec, error) {
	kind := Kind(strings.ToLower(strings.TrimSpace(c.Type)))
	info, ok := kinds[kind]
	if !ok {
		if c.Type == "" {
			return Spec{}, fmt.Errorf("falta o tipo (type): use %s", strings.Join(KindNames(), ", "))
		}
		return Spec{}, fmt.Errorf("tipo %q desconhecido: use %s", c.Type, strings.Join(KindNames(), ", "))
	}

	target := strings.TrimSpace(c.Target)
	if target == "" {
		return Spec{}, fmt.Errorf("%s sem alvo (target)", kind)
	}

	spec := Spec{Name: c.Name, Kind: kind, Timeout: defaultTimeout, WarnDays: DefaultWarnDays}

	if c.Timeout != "" {
		d, err := time.ParseDuration(c.Timeout)
		if err != nil || d <= 0 {
			return Spec{}, fmt.Errorf("timeout %q inválido (exemplos: 5s, 1m)", c.Timeout)
		}
		spec.Timeout = d
	}

	if c.WarnDays != nil {
		if *c.WarnDays < 0 {
			return Spec{}, fmt.Errorf("warn_days não pode ser negativo")
		}
		if kind != KindTLS && kind != KindHTTP {
			return Spec{}, fmt.Errorf("warn_days só se aplica a tls e http")
		}
		spec.WarnDays = *c.WarnDays
	}

	if c.ExpectStatus != 0 {
		if kind != KindHTTP {
			return Spec{}, fmt.Errorf("expect_status só se aplica a http")
		}
		if c.ExpectStatus < 100 || c.ExpectStatus > 599 {
			return Spec{}, fmt.Errorf("expect_status %d fora da faixa HTTP", c.ExpectStatus)
		}
		spec.ExpectStatus = c.ExpectStatus
	}

	if c.Follow {
		if kind != KindHTTP {
			return Spec{}, fmt.Errorf("follow só se aplica a http")
		}
		spec.Follow = true
	}

	if c.CAFile != "" {
		if !spec.usesTLS(kind, info, c) {
			return Spec{}, fmt.Errorf("ca_file só se aplica a checagem com TLS")
		}
		spec.CAFile = c.CAFile
	}

	switch {
	case kind == KindHTTP:
		if err := spec.parseURL(target); err != nil {
			return Spec{}, err
		}
	case kind == KindDNS:
		if strings.Contains(target, "://") || strings.ContainsAny(target, "/ ") {
			return Spec{}, fmt.Errorf("dns espera só o nome, sem esquema nem caminho: %q", target)
		}
		spec.Host = strings.TrimSuffix(target, ".")
		spec.Target = spec.Host
	default:
		if err := spec.parseHostPort(target, info); err != nil {
			return Spec{}, err
		}
	}

	if c.TLS != nil && kind != KindTLS {
		switch {
		case info.tlsForced && !*c.TLS:
			return Spec{}, fmt.Errorf("%s sempre usa TLS; tls: false não se aplica", kind)
		case !info.tlsOptional && !info.tlsForced:
			return Spec{}, fmt.Errorf("tls não se aplica a %s (o TLS dele é negociado dentro do protocolo, ou não existe)", kind)
		}
	}
	switch {
	case info.tlsForced, kind == KindTLS:
		spec.TLS = true
	case info.tlsOptional && c.TLS != nil:
		spec.TLS = *c.TLS
	case info.tlsOptional:
		spec.TLS = spec.Port == info.tlsPort
	}

	return spec, nil
}

// usesTLS diz se a checagem pode envolver TLS, para recusar ca_file onde não
// teria efeito (o http decide pelo esquema da URL, então sempre pode).
func (s *Spec) usesTLS(kind Kind, info kindInfo, c core.Check) bool {
	return kind == KindHTTP || kind == KindTLS || info.tlsForced || (info.tlsOptional && (c.TLS == nil || *c.TLS))
}

func (s *Spec) parseHostPort(target string, info kindInfo) error {
	if strings.Contains(target, "://") {
		return fmt.Errorf("%s espera host ou host:porta, não URL: %q", s.Kind, target)
	}

	host, portStr, err := net.SplitHostPort(target)
	if err != nil {
		// Sem porta: vale a padrão do tipo, quando existe.
		if strings.Count(target, ":") > 1 && !strings.HasPrefix(target, "[") {
			return fmt.Errorf("IPv6 precisa de colchetes: [%s]:porta", target)
		}
		if strings.Contains(target, ":") {
			return fmt.Errorf("alvo inválido %q: %v", target, err)
		}
		if info.port == 0 {
			return fmt.Errorf("%s precisa da porta: %q (use host:porta)", s.Kind, target)
		}
		host, portStr = target, strconv.Itoa(info.port)
	}

	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return fmt.Errorf("porta inválida em %q", target)
	}
	if host == "" {
		return fmt.Errorf("alvo sem host: %q", target)
	}

	s.Host, s.Port = host, port
	s.Target = s.Address()
	return nil
}

// secretQueryParams são nomes de parâmetro de URL que carregam segredo: chave
// de Function (code), SAS (sig), tokens. O arquivo de perfis não guarda
// segredo, e uma URL com eles é recusada em vez de guardada.
var secretQueryParams = []string{"code", "sig", "key", "apikey", "api_key", "api-key", "token", "access_token", "password", "secret"}

func (s *Spec) parseURL(target string) error {
	u, err := url.Parse(target)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return fmt.Errorf("http espera URL completa (http:// ou https://): %q", target)
	}
	if u.User != nil {
		return fmt.Errorf("URL com usuário/senha não é aceita: o arquivo de perfis não guarda segredo")
	}
	for name := range u.Query() {
		for _, secret := range secretQueryParams {
			if strings.EqualFold(name, secret) {
				return fmt.Errorf("URL com parâmetro %q não é aceita: ele carrega segredo, e o arquivo de perfis não guarda segredo", name)
			}
		}
	}

	s.url = u.String()
	s.Host = u.Hostname()

	shown := *u
	if shown.RawQuery != "" {
		// O relatório pode ir para log de pipeline; a query fica de fora
		// mesmo sem parâmetro reconhecido como segredo.
		shown.RawQuery = ""
		shown.ForceQuery = false
		s.Target = shown.String() + "?…"
	} else {
		s.Target = shown.String()
	}
	return nil
}

// ParseFlag lê uma checagem passada como "tipo=alvo" na linha de comando.
func ParseFlag(v string) (core.Check, error) {
	kind, target, ok := strings.Cut(v, "=")
	if !ok || kind == "" || target == "" {
		return core.Check{}, fmt.Errorf("--check espera tipo=alvo, ex.: tls=api.exemplo.com ou postgres=db.exemplo.com:5432 (recebido %q)", v)
	}
	return core.Check{Type: kind, Target: target}, nil
}
