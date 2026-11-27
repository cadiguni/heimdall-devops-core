package main

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"

	azurex "github.com/cadiguni/heimdall-devops-core/internal/azure"
	pipelinedoctor "github.com/cadiguni/heimdall-devops-core/internal/pipeline"
)

func newPipelineCmd(gf *globalFlags) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "pipeline",
		Aliases: []string{"pipe"},
		Short:   "Diagnóstico de pipelines (Azure DevOps)",
		Long: `Módulo Pipeline Doctor.

Subcomandos disponíveis:

  diagnose     lê o log de uma execução (arquivo ou link) e aponta as falhas que reconhece
  variables    inspeciona os Variable Groups de um projeto
  connections  lista as service connections e o que depende de segredo que vence
  references   mostra onde uma assinatura ainda é citada`,
		// Sem NoArgs, um subcomando errado seria engolido como argumento e o
		// erro sairia sobre a flag seguinte, escondendo a causa.
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return cmd.Help()
		},
	}

	cmd.AddCommand(newDiagnoseCmd(gf))
	cmd.AddCommand(newVariablesCmd(gf))
	cmd.AddCommand(newConnectionsCmd(gf))
	cmd.AddCommand(newReferencesCmd(gf))

	return cmd
}

type diagnoseOptions struct {
	targetOptions

	logPath        string
	runID          int
	runURL         string
	output         string
	failOnFindings bool
}

// newBuildReader é o ponto onde o teste troca o Azure DevOps por um fake.
var newBuildReader = func(org, project string) (azurex.BuildReader, string, error) {
	client, err := azurex.NewDevOpsClient(org, project)
	if err != nil {
		return nil, "", err
	}
	return client, client.ProjectURL(), nil
}

func newDiagnoseCmd(_ *globalFlags) *cobra.Command {
	opts := diagnoseOptions{}

	cmd := &cobra.Command{
		Use:   "diagnose",
		Short: "Lê um log de pipeline e aponta as falhas conhecidas",
		Long: `Varre um log de pipeline e reconhece falhas conhecidas, dizendo em cada caso
qual costuma ser a causa e o que fazer. Quando o log traz dado suficiente,
monta o comando de correção — por exemplo o 'terraform import' com endereço e
ID já preenchidos.

O log pode vir de três lugares:

  --log arquivo   um arquivo (ou "-" para stdin)
  --url link      o link da execução, copiado da barra de endereço do portal
  --run id        o buildId, com --org/--project ou --profile

Com --url ou --run o heimdall lê a timeline da execução, acha as tasks que
falharam e baixa só o log delas. Quando o log da task que falhou não traz o
backend (o init roda em outra task), ele é lido das tasks anteriores do mesmo
job, e o comando de import sai apontando ao state da execução.

O catálogo de assinaturas veio de falhas reais. Erros que são só consequência
("TerraformPlanFailed", "failed with exit code 1") ficam de fora de propósito:
aparecem em toda falha e não apontam para causa nenhuma.

Somente leitura: nada é executado, os comandos sugeridos são impressos para
você conferir e rodar.

Exemplos:

  heimdall pipeline diagnose --log build.log
  terraform plan 2>&1 | heimdall pipeline diagnose --log -
  heimdall pipeline diagnose --url 'https://dev.azure.com/minhaorg/MeuProjeto/_build/results?buildId=123'
  heimdall pipeline diagnose --run 123 --profile devops
  heimdall pipeline diagnose --run 123 --profile devops -o markdown > resumo.md`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runDiagnose(cmd, &opts)
		},
	}

	cmd.Flags().StringVar(&opts.logPath, "log", "", `arquivo de log ("-" lê do stdin)`)
	cmd.Flags().IntVar(&opts.runID, "run", 0, "buildId da execução a diagnosticar (com --org/--project ou --profile)")
	cmd.Flags().StringVar(&opts.runURL, "url", "", "link da execução no portal (.../_build/results?buildId=N)")
	opts.bindDevOps(cmd)
	cmd.Flags().BoolVar(&opts.failOnFindings, "fail-on-findings", false,
		"sair com código 2 quando houver achado de erro (para usar como passo de pipeline)")
	cmd.Flags().StringVarP(&opts.output, "output", "o", "text", "formato da saída: text, json ou markdown")

	return cmd
}

func runDiagnose(cmd *cobra.Command, opts *diagnoseOptions) error {
	switch opts.output {
	case "text", "json", "markdown":
	default:
		return fmt.Errorf("formato de saída inválido: %q (use text, json ou markdown)", opts.output)
	}

	sources := 0
	for _, set := range []bool{opts.logPath != "", opts.runID != 0, opts.runURL != ""} {
		if set {
			sources++
		}
	}
	if sources != 1 {
		return fmt.Errorf("informe exatamente uma origem do log: --log, --run ou --url")
	}

	if opts.logPath == "" {
		return runDiagnoseBuild(cmd, opts)
	}

	in, closeIn, source, err := openLogInput(cmd, opts.logPath)
	if err != nil {
		return err
	}
	defer closeIn()

	diagnosis, err := pipelinedoctor.Diagnose(in, source)
	if err != nil {
		return err
	}

	out := cmd.OutOrStdout()
	switch opts.output {
	case "json":
		err = encodeJSON(out, diagnosis)
	case "markdown":
		err = pipelinedoctor.WriteMarkdown(out, diagnosis)
	default:
		err = pipelinedoctor.WriteReport(out, diagnosis)
	}
	if err != nil && !isBrokenPipe(err) {
		return err
	}

	// Aviso não reprova: "argumento depreciado" aparece em execução saudável e
	// derrubaria a pipeline sem haver o que corrigir agora.
	if opts.failOnFindings && len(diagnosis.Errors()) > 0 {
		return &exitError{code: exitCodeBlocked}
	}
	return nil
}

// runDiagnoseBuild diagnostica uma execução lida direto do Azure DevOps.
func runDiagnoseBuild(cmd *cobra.Command, opts *diagnoseOptions) error {
	buildID := opts.runID
	if opts.runURL != "" {
		ref, err := pipelinedoctor.ParseBuildURL(opts.runURL)
		if err != nil {
			return err
		}
		// O link já diz organização e projeto. Uma flag que contradiz o link
		// é engano de quem digitou, e escolher um dos dois em silêncio
		// diagnosticaria a execução de outro projeto.
		if opts.org != "" && !strings.EqualFold(opts.org, ref.Org) {
			return fmt.Errorf("--org %q contradiz a organização do link (%q)", opts.org, ref.Org)
		}
		if opts.project != "" && !strings.EqualFold(opts.project, ref.Project) {
			return fmt.Errorf("--project %q contradiz o projeto do link (%q)", opts.project, ref.Project)
		}
		opts.org, opts.project = ref.Org, ref.Project
		buildID = ref.BuildID
	}
	if buildID < 0 {
		return fmt.Errorf("--run precisa ser um buildId positivo")
	}

	devops, err := opts.resolveDevOps()
	if err != nil {
		return err
	}

	reader, projectURL, err := newBuildReader(devops.Org, devops.Project)
	if err != nil {
		return err
	}

	run, err := pipelinedoctor.DiagnoseRun(cmd.Context(), reader, buildID)
	if err != nil {
		return err
	}
	run.Project = projectURL

	out := cmd.OutOrStdout()
	switch opts.output {
	case "json":
		err = encodeJSON(out, run)
	case "markdown":
		err = pipelinedoctor.WriteRunMarkdown(out, run)
	default:
		err = pipelinedoctor.WriteRunReport(out, run)
	}
	if err != nil && !isBrokenPipe(err) {
		return err
	}

	if opts.failOnFindings && run.ErrorCount() > 0 {
		return &exitError{code: exitCodeBlocked}
	}
	return nil
}

func openLogInput(cmd *cobra.Command, path string) (io.Reader, func(), string, error) {
	if path == "-" {
		return cmd.InOrStdin(), func() {}, "stdin", nil
	}

	f, err := os.Open(path)
	if err != nil {
		return nil, nil, "", fmt.Errorf("não foi possível ler o log: %w", err)
	}
	return f, func() { f.Close() }, path, nil
}
