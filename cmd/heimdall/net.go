package main

import (
	"crypto/x509"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"

	"github.com/cadiguni/heimdall-devops-core/internal/core"
	"github.com/cadiguni/heimdall-devops-core/internal/netcheck"
)

// exitCodeWarnOnly é o código de saída quando só houve aviso e o
// --fail-on-warn pediu para reprovar. Separado da falha (2) para a pipeline
// poder distinguir "certificado vence em 20 dias" de "o banco não responde".
const exitCodeWarnOnly = 3

func newNetCmd(gf *globalFlags) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "net",
		Short: "Diagnóstico rápido de rede e ambientes",
		Long: `Diagnóstico de rede e ambientes.

Subcomandos disponíveis:

  check   testa em paralelo DNS, portas, TLS, HTTP, bancos e filas`,
		// Sem NoArgs, um subcomando errado seria engolido como argumento e o
		// erro sairia sobre a flag seguinte, escondendo a causa.
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return cmd.Help()
		},
	}
	cmd.AddCommand(newNetCheckCmd(gf))
	return cmd
}

type netCheckOptions struct {
	targetOptions

	checks     []string
	caFile     string
	timeout    time.Duration
	parallel   int
	failOnWarn bool
	output     string
}

func newNetCheckCmd(gf *globalFlags) *cobra.Command {
	opts := netCheckOptions{}

	cmd := &cobra.Command{
		Use:   "check",
		Short: "Testa em paralelo a conectividade de um ambiente",
		Long: `Testa, a partir desta máquina e em paralelo, se um ambiente responde: DNS,
porta TCP, handshake e validade de certificado TLS, resposta HTTP, e o começo
do protocolo de bancos e filas.

As checagens vêm do bloco 'checks' de um perfil do .heimdall.yaml (um perfil
por cliente ou ambiente) e/ou de --check tipo=alvo na linha de comando:

  profiles:
    cliente-prod:
      checks:
        - {type: dns,        target: api.exemplo.com}
        - {type: tls,        target: api.exemplo.com, warn_days: 20}
        - {type: http,       target: https://api.exemplo.com/health, expect_status: 200}
        - {type: http,       target: http://site.exemplo.com, follow: true}
        - {type: tls,        target: portal.interno, ca_file: ca-cliente.pem}
        - {type: tcp,        target: 10.0.0.5:22}
        - {type: postgres,   target: db.exemplo.com}
        - {type: sqlserver,  target: sql.exemplo.com:1433}
        - {type: mysql,      target: mysql.exemplo.com}
        - {type: redis,      target: cache.exemplo.com:6380}
        - {type: rabbitmq,   target: mq.exemplo.com}
        - {type: servicebus, target: ns.servicebus.windows.net}

Tipos: dns, tcp, tls, http, postgres, mysql, sqlserver, redis, rabbitmq,
servicebus. Sem porta, vale a padrão do tipo. Redis e RabbitMQ ligam TLS
sozinhos na porta TLS padrão (6380, 5671), ou com 'tls: true'.

Certificado: o tls (e o https) diz por que a cadeia não fecha — autoassinado,
intermediário faltando no servidor (o navegador abre, curl/Java/.NET não),
CA interna, intermediário vencido, nome errado, TLS antigo. Para CA interna
de cliente, 'ca_file: ca-cliente.pem' na checagem (relativo ao .heimdall.yaml)
ou --ca-file nas avulsas. Com -v, a cadeia enviada pelo servidor é listada.

Link como no curl: 'follow: true' segue redirecionamentos (curl -L) e mostra
o caminho. URL http:// que não termina em HTTPS vira aviso.

Nenhuma checagem autentica, e o perfil não aceita usuário nem senha. As de
banco e fila falam só o começo do protocolo — o suficiente para provar que é
o serviço certo respondendo, e não um proxy ou outro serviço na mesma porta.

Somente leitura. Códigos de saída: 0 tudo ok (avisos não reprovam), 2 alguma
falha, 3 só avisos com --fail-on-warn.

Exemplos:

  heimdall net check --profile cliente-prod
  heimdall net check --check tls=api.exemplo.com --check http=https://api.exemplo.com/health
  heimdall net check --profile cliente-prod --check tcp=10.0.0.5:3389 -o json
  heimdall net check -v --check tls=portal.interno --ca-file ca-cliente.pem`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runNetCheck(cmd, &opts, gf.verbose)
		},
	}

	opts.bindProfile(cmd)
	cmd.Flags().StringArrayVar(&opts.checks, "check", nil, "checagem avulsa tipo=alvo (repetível), somada às do perfil")
	cmd.Flags().StringVar(&opts.caFile, "ca-file", "", "PEM de uma CA interna em que as checagens avulsas (--check) confiam, além das raízes do sistema")
	cmd.Flags().DurationVar(&opts.timeout, "timeout", 5*time.Second, "tempo máximo de cada checagem (o perfil pode sobrescrever por checagem)")
	cmd.Flags().IntVar(&opts.parallel, "parallel", 16, "checagens simultâneas")
	cmd.Flags().BoolVar(&opts.failOnWarn, "fail-on-warn", false, "sair com código 3 quando houver só avisos (ex.: certificado perto de vencer)")
	bindOutput(cmd, &opts.output)

	return cmd
}

func runNetCheck(cmd *cobra.Command, opts *netCheckOptions, verbose bool) error {
	if err := validateOutput(opts.output); err != nil {
		return err
	}
	if opts.timeout <= 0 {
		return fmt.Errorf("--timeout precisa ser positivo")
	}

	profile, err := opts.loadProfile()
	if err != nil {
		return err
	}

	raw := append([]core.Check{}, profile.Checks...)
	for _, v := range opts.checks {
		c, err := netcheck.ParseFlag(v)
		if err != nil {
			return err
		}
		raw = append(raw, c)
	}
	if len(raw) == 0 {
		if opts.profile != "" {
			return fmt.Errorf("nenhuma checagem: o perfil %q não tem 'checks' e nenhuma --check foi passada", opts.profile)
		}
		return fmt.Errorf("nenhuma checagem: use --profile com um bloco 'checks' ou --check tipo=alvo")
	}

	// ca_file relativo é relativo ao arquivo de perfis, não ao diretório de
	// onde se roda: o perfil e a CA do cliente andam juntos.
	baseDir := ""
	if opts.profile != "" {
		if path, err := opts.findConfig(); err == nil {
			baseDir = filepath.Dir(path)
		}
	}
	fromProfile := len(profile.Checks)

	specs := make([]netcheck.Spec, 0, len(raw))
	pools := map[string]*x509.CertPool{}
	for i, c := range raw {
		where := fmt.Sprintf("checagem %d", i+1)
		if c.Name != "" {
			where += fmt.Sprintf(" (%s)", c.Name)
		}

		if i >= fromProfile && opts.caFile != "" {
			c.CAFile = opts.caFile
		} else if c.CAFile != "" && !filepath.IsAbs(c.CAFile) && baseDir != "" {
			c.CAFile = filepath.Join(baseDir, c.CAFile)
		}

		spec, err := netcheck.Normalize(c, opts.timeout)
		if err != nil {
			return fmt.Errorf("%s: %w", where, err)
		}
		if spec.CAFile != "" {
			pool, ok := pools[spec.CAFile]
			if !ok {
				if pool, err = netcheck.LoadCAFile(spec.CAFile); err != nil {
					return fmt.Errorf("%s: %w", where, err)
				}
				pools[spec.CAFile] = pool
			}
			spec.Roots = pool
		}
		specs = append(specs, spec)
	}

	origin, _ := os.Hostname()
	if origin == "" {
		origin = "?"
	}

	runner := &netcheck.Runner{Concurrency: opts.parallel}
	report := &netcheck.Report{
		Profile: opts.profile,
		Origin:  origin,
		Results: runner.Run(cmd.Context(), specs),
	}

	out := cmd.OutOrStdout()
	if opts.output == "json" {
		err = encodeJSON(out, report)
	} else {
		err = netcheck.WriteReport(out, report, verbose)
	}
	if err != nil && !isBrokenPipe(err) {
		return err
	}

	_, warn, failed := report.Counts()
	switch {
	case failed > 0:
		return &exitError{code: exitCodeBlocked}
	case warn > 0 && opts.failOnWarn:
		return &exitError{code: exitCodeWarnOnly}
	}
	return nil
}
