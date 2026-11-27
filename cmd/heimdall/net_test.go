package main

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func perfilDeChecks(t *testing.T, yaml string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), ".heimdall.yaml")
	if err := os.WriteFile(path, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestNetCheckPerfilEFlagJuntos(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()

	fechada, _ := net.Listen("tcp", "127.0.0.1:0")
	portaFechada := fechada.Addr().String()
	fechada.Close()

	cfg := perfilDeChecks(t, `
profiles:
  cliente-teste:
    descricao: ambiente de teste
    checks:
      - name: porta da api
        type: tcp
        target: `+ln.Addr().String()+`
`)

	out, err := runCLI(t, "", "net", "check", "--profile", "cliente-teste", "--config", cfg,
		"--check", "tcp="+portaFechada, "--timeout", "2s")

	var exitErr *exitError
	if !errors.As(err, &exitErr) || exitErr.code != exitCodeBlocked {
		t.Fatalf("erro = %v, quero código %d\n%s", err, exitCodeBlocked, out)
	}
	for _, want := range []string{
		"Perfil: cliente-teste",
		"porta da api (" + ln.Addr().String() + ")",
		"FALHA",
		"Resumo: 1 ok, 0 aviso(s), 1 falha(s)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("saída não contém %q:\n%s", want, out)
		}
	}
	// Perfil primeiro, flag depois: a ordem do relatório é a da entrada.
	if strings.Index(out, "porta da api") > strings.Index(out, portaFechada) {
		t.Errorf("ordem trocada:\n%s", out)
	}
}

// O perfil não guarda segredo: senha numa checagem é recusada na leitura.
func TestNetCheckPerfilRecusaSenha(t *testing.T) {
	cfg := perfilDeChecks(t, `
profiles:
  p:
    checks:
      - type: postgres
        target: db.exemplo.com
        password: hunter2
`)
	_, err := runCLI(t, "", "net", "check", "--profile", "p", "--config", cfg)
	if err == nil || !strings.Contains(err.Error(), "password") {
		t.Errorf("erro = %v", err)
	}
}

func TestNetCheckErrosDeEntrada(t *testing.T) {
	semChecks := perfilDeChecks(t, "profiles:\n  vazio:\n    org: x\n")

	cases := []struct {
		args []string
		want string
	}{
		{[]string{}, "nenhuma checagem"},
		{[]string{"--profile", "vazio", "--config", semChecks}, `perfil "vazio" não tem 'checks'`},
		{[]string{"--check", "tls"}, "tipo=alvo"},
		{[]string{"--check", "ftp=x"}, "checagem 1: tipo \"ftp\" desconhecido"},
		{[]string{"--check", "tcp=x:1", "-o", "yaml"}, "formato de saída inválido"},
	}
	for _, c := range cases {
		_, err := runCLI(t, "", append([]string{"net", "check"}, c.args...)...)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%v: erro = %v, quero %q", c.args, err, c.want)
		}
	}
}

// ca_file relativo é relativo ao arquivo de perfis, não ao diretório atual:
// o perfil e a CA do cliente andam juntos.
func TestNetCheckCAFileRelativoAoPerfil(t *testing.T) {
	cfg := perfilDeChecks(t, `
profiles:
  cliente:
    checks:
      - {type: tls, target: portal.interno, ca_file: certs/ca-cliente.pem}
`)
	_, err := runCLI(t, "", "net", "check", "--profile", "cliente", "--config", cfg)
	want := filepath.Join(filepath.Dir(cfg), "certs", "ca-cliente.pem")
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("erro = %v, quero o caminho %s", err, want)
	}
}
