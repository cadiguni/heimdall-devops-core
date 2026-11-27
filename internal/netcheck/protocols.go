package netcheck

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"time"
)

// checkProtocol conecta e fala o mínimo do protocolo para identificar o
// serviço. Nenhuma credencial é enviada: o que se prova é "o serviço certo
// responde nesta porta, a partir desta máquina", não "consigo logar".
func (r *Runner) checkProtocol(ctx context.Context, spec Spec) Result {
	start := time.Now()
	conn, cert, err := r.dial(ctx, spec)
	if err != nil {
		return Result{Status: StatusFail, Detail: err.Error(), Cert: cert}
	}
	defer conn.Close()

	if deadline, ok := ctx.Deadline(); ok {
		conn.SetDeadline(deadline)
	}

	var status Status
	var detail string
	switch spec.Kind {
	case KindPostgres:
		status, detail = probePostgres(conn)
	case KindMySQL:
		status, detail = probeMySQL(conn)
	case KindSQLServer:
		status, detail = probeSQLServer(conn)
	case KindRedis:
		status, detail = probeRedis(conn)
	case KindRabbitMQ:
		status, detail = probeAMQP091(conn)
	case KindServiceBus:
		status, detail = probeAMQP10(conn)
	default:
		return fail(fmt.Sprintf("tipo %s sem checagem implementada", spec.Kind))
	}

	if status == StatusFail && detail == "" {
		detail = "sem resposta"
	}
	res := Result{Status: status, Detail: detail, Latency: time.Since(start), Cert: cert}
	if cert != nil {
		res.Detail += fmt.Sprintf(" · TLS, certificado vence em %d dias", cert.DaysLeft)
		if res.Status == StatusOK && cert.DaysLeft < DefaultWarnDays {
			res.Status = StatusWarn
		}
	}
	return res
}

// dial abre a conexão, com TLS verificado quando a checagem pede.
func (r *Runner) dial(ctx context.Context, spec Spec) (net.Conn, *CertInfo, error) {
	raw, err := r.dialTCP(ctx, spec)
	if err != nil {
		return nil, nil, fmt.Errorf("%s", describeErr(err, spec.Timeout))
	}
	if !spec.TLS {
		return raw, nil, nil
	}

	conn := tls.Client(raw, &tls.Config{ServerName: spec.Host, RootCAs: r.roots(spec)})
	if err := conn.HandshakeContext(ctx); err != nil {
		raw.Close()
		var certErr *tls.CertificateVerificationError
		if errors.As(err, &certErr) && len(certErr.UnverifiedCertificates) > 0 {
			info := r.analyzeChain(ctx, certErr.UnverifiedCertificates, spec.Host, r.roots(spec), 0)
			if info != nil && info.VerifyError != "" {
				return nil, info, fmt.Errorf("TLS recusado: %s", info.VerifyError)
			}
		}
		return nil, nil, fmt.Errorf("handshake TLS falhou: %s", describeErr(err, spec.Timeout))
	}
	state := conn.ConnectionState()
	return conn, r.analyzeChain(ctx, state.PeerCertificates, spec.Host, r.roots(spec), state.Version), nil
}

func readErr(err error) string {
	if isTimeout(err) {
		return "a porta aceitou a conexão, mas o serviço não respondeu ao protocolo"
	}
	if err == io.EOF || err == io.ErrUnexpectedEOF {
		return "a porta aceitou a conexão e fechou sem responder (outro serviço, ou proxy recusando)"
	}
	return describeErr(err, 0)
}

// probePostgres manda o SSLRequest, a única mensagem do protocolo que o
// servidor responde antes de qualquer autenticação: um byte, 'S' ou 'N'.
func probePostgres(conn net.Conn) (Status, string) {
	// comprimento 8, código 80877103 (1234.5679)
	if _, err := conn.Write([]byte{0, 0, 0, 8, 0x04, 0xd2, 0x16, 0x2f}); err != nil {
		return StatusFail, readErr(err)
	}
	b := make([]byte, 1)
	if _, err := io.ReadFull(conn, b); err != nil {
		return StatusFail, readErr(err)
	}
	switch b[0] {
	case 'S':
		return StatusOK, "Postgres respondeu; aceita TLS"
	case 'N':
		return StatusOK, "Postgres respondeu; NÃO aceita TLS"
	default:
		return StatusFail, fmt.Sprintf("algo respondeu na porta, mas não como Postgres (byte 0x%02x)", b[0])
	}
}

// probeMySQL lê o cumprimento que o servidor MySQL/MariaDB manda sozinho ao
// aceitar a conexão.
func probeMySQL(conn net.Conn) (Status, string) {
	header := make([]byte, 4)
	if _, err := io.ReadFull(conn, header); err != nil {
		return StatusFail, readErr(err)
	}
	n := int(header[0]) | int(header[1])<<8 | int(header[2])<<16
	if n == 0 || n > 1<<16 {
		return StatusFail, "algo respondeu na porta, mas não como MySQL"
	}
	payload := make([]byte, min(n, 1024))
	if _, err := io.ReadFull(conn, payload); err != nil {
		return StatusFail, readErr(err)
	}

	switch payload[0] {
	case 0x0a:
		version, _, _ := bytes.Cut(payload[1:], []byte{0})
		return StatusOK, fmt.Sprintf("MySQL respondeu (servidor %s)", printable(string(version)))
	case 0xff:
		// Pacote de erro antes do login: o caso clássico é "Host 'x' is not
		// allowed to connect", ou seja firewall do próprio banco.
		msg := ""
		if len(payload) > 3 {
			msg = string(payload[3:])
			if strings.HasPrefix(msg, "#") && len(msg) > 6 {
				msg = msg[6:]
			}
		}
		return StatusFail, "MySQL recusou esta origem: " + printable(msg)
	default:
		return StatusFail, "algo respondeu na porta, mas não como MySQL"
	}
}

// sqlServerPrelogin é um pacote TDS PRELOGIN mínimo: versão e criptografia.
// É a primeira mensagem de todo cliente, antes de qualquer credencial.
var sqlServerPrelogin = []byte{
	// cabeçalho TDS: tipo 0x12 (prelogin), status fim de mensagem, tamanho 26
	0x12, 0x01, 0x00, 0x1a, 0x00, 0x00, 0x01, 0x00,
	// opção VERSION no offset 11, 6 bytes
	0x00, 0x00, 0x0b, 0x00, 0x06,
	// opção ENCRYPTION no offset 17, 1 byte
	0x01, 0x00, 0x11, 0x00, 0x01,
	// fim das opções
	0xff,
	// versão do cliente (zerada) e criptografia: desligada
	0, 0, 0, 0, 0, 0,
	0x00,
}

func probeSQLServer(conn net.Conn) (Status, string) {
	if _, err := conn.Write(sqlServerPrelogin); err != nil {
		return StatusFail, readErr(err)
	}
	header := make([]byte, 8)
	if _, err := io.ReadFull(conn, header); err != nil {
		return StatusFail, readErr(err)
	}
	if header[0] != 0x04 {
		return StatusFail, fmt.Sprintf("algo respondeu na porta, mas não como SQL Server (tipo 0x%02x)", header[0])
	}
	n := int(binary.BigEndian.Uint16(header[2:4])) - 8
	if n <= 0 || n > 4096 {
		return StatusOK, "SQL Server respondeu"
	}
	payload := make([]byte, n)
	if _, err := io.ReadFull(conn, payload); err != nil {
		return StatusOK, "SQL Server respondeu"
	}

	version, encryption := parsePrelogin(payload)
	detail := "SQL Server respondeu"
	var extra []string
	if version != "" {
		extra = append(extra, "versão "+version)
	}
	if encryption != "" {
		extra = append(extra, "criptografia "+encryption)
	}
	if len(extra) > 0 {
		detail += " (" + strings.Join(extra, ", ") + ")"
	}
	return StatusOK, detail
}

func parsePrelogin(p []byte) (version, encryption string) {
	for i := 0; i+5 <= len(p) && p[i] != 0xff; i += 5 {
		off := int(binary.BigEndian.Uint16(p[i+1:]))
		ln := int(binary.BigEndian.Uint16(p[i+3:]))
		if off+ln > len(p) {
			continue
		}
		switch p[i] {
		case 0x00:
			if ln >= 4 {
				version = fmt.Sprintf("%d.%d.%d", p[off], p[off+1], binary.BigEndian.Uint16(p[off+2:]))
			}
		case 0x01:
			if ln >= 1 {
				encryption = map[byte]string{0: "opcional", 1: "ligada", 2: "não suportada", 3: "obrigatória"}[p[off]]
			}
		}
	}
	return version, encryption
}

// probeRedis manda PING. Com senha configurada a resposta é NOAUTH, que já
// prova que é Redis — e é o caso normal do Azure Cache for Redis.
func probeRedis(conn net.Conn) (Status, string) {
	if _, err := conn.Write([]byte("PING\r\n")); err != nil {
		return StatusFail, readErr(err)
	}
	line, err := bufio.NewReaderSize(io.LimitReader(conn, 512), 512).ReadString('\n')
	if err != nil && line == "" {
		return StatusFail, readErr(err)
	}
	line = strings.TrimSpace(line)

	switch {
	case strings.HasPrefix(line, "+PONG"):
		return StatusOK, "Redis respondeu PONG, sem pedir autenticação"
	case strings.HasPrefix(line, "-NOAUTH"), strings.HasPrefix(line, "-WRONGPASS"):
		return StatusOK, "Redis respondeu (exige autenticação)"
	case strings.HasPrefix(line, "-"):
		return StatusWarn, "Redis respondeu com erro: " + printable(strings.TrimPrefix(line, "-"))
	default:
		return StatusFail, "algo respondeu na porta, mas não como Redis"
	}
}

// probeAMQP091 manda o cabeçalho do AMQP 0-9-1 (RabbitMQ). O servidor
// responde com Connection.Start, um frame de método (tipo 1), ou com o
// cabeçalho da versão que ele fala.
func probeAMQP091(conn net.Conn) (Status, string) {
	if _, err := conn.Write([]byte("AMQP\x00\x00\x09\x01")); err != nil {
		return StatusFail, readErr(err)
	}
	b := make([]byte, 8)
	n, err := io.ReadAtLeast(conn, b, 1)
	if n == 0 {
		return StatusFail, readErr(err)
	}
	switch {
	case b[0] == 0x01:
		return StatusOK, "RabbitMQ (AMQP 0-9-1) respondeu"
	case n >= 4 && string(b[:4]) == "AMQP":
		return StatusWarn, fmt.Sprintf("servidor AMQP, mas de outra versão (% x)", b[4:n])
	default:
		return StatusFail, "algo respondeu na porta, mas não como AMQP"
	}
}

// probeAMQP10 manda o cabeçalho SASL do AMQP 1.0, o que o Service Bus e o
// Event Hubs exigem antes de qualquer coisa. O servidor ecoa o cabeçalho.
func probeAMQP10(conn net.Conn) (Status, string) {
	header := []byte("AMQP\x03\x01\x00\x00")
	if _, err := conn.Write(header); err != nil {
		return StatusFail, readErr(err)
	}
	b := make([]byte, 8)
	if _, err := io.ReadFull(conn, b); err != nil {
		return StatusFail, readErr(err)
	}
	switch {
	case bytes.Equal(b, header):
		return StatusOK, "AMQP 1.0 respondeu (Service Bus / Event Hubs)"
	case string(b[:4]) == "AMQP":
		return StatusWarn, fmt.Sprintf("servidor AMQP, mas de outra versão (% x)", b[4:])
	default:
		return StatusFail, "algo respondeu na porta, mas não como AMQP"
	}
}

// printable limpa texto vindo do servidor antes de ele ir para o relatório.
func printable(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
	if r := []rune(s); len(r) > 160 {
		s = string(r[:160]) + "…"
	}
	return strings.TrimSpace(s)
}
