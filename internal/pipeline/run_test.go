package pipeline

import (
	"context"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/cadiguni/heimdall-devops-core/internal/azure"
)

func TestParseBuildURL(t *testing.T) {
	cases := []struct {
		raw  string
		want BuildRef
	}{
		{
			"https://dev.azure.com/minhaorg/MeuProjeto/_build/results?buildId=123&view=logs&j=abc&t=def",
			BuildRef{"minhaorg", "MeuProjeto", 123},
		},
		{
			"https://minhaorg.visualstudio.com/MeuProjeto/_build/results?buildId=45",
			BuildRef{"minhaorg", "MeuProjeto", 45},
		},
		{
			// Projeto com espaço chega codificado na barra de endereço.
			"https://dev.azure.com/minhaorg/Meu%20Projeto/_build/results?buildId=7",
			BuildRef{"minhaorg", "Meu Projeto", 7},
		},
		{
			// É o que o YAML monta com $(System.CollectionUri)$(System.TeamProject):
			// o espaço chega cru.
			"https://dev.azure.com/minhaorg/Meu Projeto/_build/results?buildId=8",
			BuildRef{"minhaorg", "Meu Projeto", 8},
		},
	}

	for _, c := range cases {
		got, err := ParseBuildURL(c.raw)
		if err != nil {
			t.Errorf("ParseBuildURL(%q): %v", c.raw, err)
			continue
		}
		if got != c.want {
			t.Errorf("ParseBuildURL(%q) = %+v, quero %+v", c.raw, got, c.want)
		}
	}
}

func TestParseBuildURLRecusa(t *testing.T) {
	for _, raw := range []string{
		"123",
		"https://github.com/org/repo/actions/runs/1",
		"https://dev.azure.com/minhaorg/MeuProjeto/_build/results",
		"https://dev.azure.com/minhaorg/MeuProjeto/_build/results?buildId=abc",
		// Release clássico tem outra API: diagnosticar o build errado é pior
		// que recusar.
		"https://dev.azure.com/minhaorg/MeuProjeto/_releaseProgress?releaseId=5",
	} {
		if _, err := ParseBuildURL(raw); err == nil {
			t.Errorf("ParseBuildURL(%q) deveria falhar", raw)
		}
	}
}

// Log como a API devolve: BOM no começo e carimbo de tempo em toda linha.
func comCarimbo(lines ...string) string {
	var b strings.Builder
	b.WriteString("\ufeff")
	for i, l := range lines {
		fmt.Fprintf(&b, "2026-10-13T12:00:%02d.1234567Z %s\n", i%60, l)
	}
	return b.String()
}

var logDoInit = comCarimbo(
	"##[section]Starting: Terraform Init",
	"/azp/_work/_tool/terraform/1.9.8/x64/terraform init -backend-config=access_key=*** "+
		"-backend-config=storage_account_name=stexemplo -backend-config=container_name=meutime "+
		"-backend-config=key=dev/app.tfstate",
	"Terraform has been successfully initialized!",
)

var logDoApply = comCarimbo(
	"##[section]Starting: Terraform Apply",
	`│ Error: a resource with the ID "/subscriptions/00000000-0000-0000-0000-000000000002/resourceGroups/appbeta-dev-rg" already exists - to be managed via Terraform this resource needs to be imported into the State. Please see the resource documentation for "azurerm_resource_group" for more information`,
	"│ ",
	"│   with azurerm_resource_group.rg[0],",
	`│   on azurerm_resource_group.tf line 2, in resource "azurerm_resource_group" "rg":`,
	"╵",
	"##[error]Error: The process '/azp/_work/_tool/terraform/1.9.8/x64/terraform' failed with exit code 1",
)

type fakeBuilds struct {
	build   azure.Build
	records []azure.TimelineRecord
	logs    map[int]string
	fetched []int
}

func (f *fakeBuilds) GetBuild(context.Context, int) (azure.Build, error) { return f.build, nil }
func (f *fakeBuilds) GetBuildTimeline(context.Context, int) ([]azure.TimelineRecord, error) {
	return f.records, nil
}
func (f *fakeBuilds) GetBuildLog(_ context.Context, _ int, logID int) (io.ReadCloser, error) {
	f.fetched = append(f.fetched, logID)
	text, ok := f.logs[logID]
	if !ok {
		return nil, fmt.Errorf("log %d não existe no fake", logID)
	}
	return io.NopCloser(strings.NewReader(text)), nil
}

func execucaoQueFalhou() *fakeBuilds {
	return &fakeBuilds{
		build: azure.Build{
			ID: 123, BuildNumber: "20261013.4", Status: "completed", Result: "failed",
			SourceBranch: "refs/heads/main", Definition: azure.DefinitionRef{Name: "infra-app"},
		},
		records: []azure.TimelineRecord{
			{ID: "s0", Type: "Stage", Name: "__default", Order: 1, Result: "failed"},
			{ID: "p1", ParentID: "s0", Type: "Phase", Name: "Job", Order: 1, Result: "failed"},
			{ID: "j1", ParentID: "p1", Type: "Job", Name: "Terraform", Order: 1, Result: "failed", Log: &azure.LogRef{ID: 1}},
			// Ordem embaralhada de propósito: a API não garante ordem.
			{ID: "t3", ParentID: "j1", Type: "Task", Name: "Terraform Apply", Order: 4, Result: "failed", Log: &azure.LogRef{ID: 5}},
			{ID: "t1", ParentID: "j1", Type: "Task", Name: "Checkout", Order: 2, Result: "succeeded", Log: &azure.LogRef{ID: 3}},
			{ID: "t2", ParentID: "j1", Type: "Task", Name: "Terraform Init", Order: 3, Result: "succeeded", Log: &azure.LogRef{ID: 4}},

			{ID: "p2", ParentID: "s0", Type: "Phase", Name: "Lento", Order: 2, Result: "failed"},
			{ID: "j2", ParentID: "p2", Type: "Job", Name: "Testes lentos", Order: 1, Result: "failed",
				Issues: []azure.Issue{
					{Type: "error", Message: "The job running on agent X ran longer than the maximum time of 60 minutes."},
					{Type: "warning", Message: "aviso que não interessa"},
				}},
		},
		logs: map[int]string{
			3: "checkout sem nada\n",
			4: logDoInit,
			5: logDoApply,
		},
	}
}

func TestDiagnoseRunAchaTaskQueFalhouEBackendDaIrma(t *testing.T) {
	src := execucaoQueFalhou()

	run, err := DiagnoseRun(context.Background(), src, 123)
	if err != nil {
		t.Fatalf("DiagnoseRun: %v", err)
	}

	if run.Definition != "infra-app" || run.Branch != "main" || run.Result != "failed" {
		t.Errorf("cabeçalho = %+v", run)
	}

	if len(run.FailedTasks) != 1 {
		t.Fatalf("tasks que falharam = %d, quero 1: %+v", len(run.FailedTasks), run.FailedTasks)
	}
	td := run.FailedTasks[0]
	if td.Task != "Terraform Apply" || td.Job != "Terraform" || td.Stage != "" || td.LogID != 5 {
		t.Errorf("task = %+v", td)
	}
	if td.BackendFrom != "Terraform Init" {
		t.Errorf("BackendFrom = %q", td.BackendFrom)
	}
	want := Backend{Account: "stexemplo", Container: "meutime", Key: "dev/app.tfstate"}
	if td.Diagnosis.Backend != want {
		t.Errorf("backend = %+v, quero %+v", td.Diagnosis.Backend, want)
	}

	// O ponto do comando: o carimbo de tempo não pode impedir o endereço de
	// ser achado, e o backend da task irmã precisa chegar ao import.
	if len(td.Diagnosis.Findings) != 1 {
		t.Fatalf("achados = %+v", td.Diagnosis.Findings)
	}
	f := td.Diagnosis.Findings[0]
	if f.Details["address"] != "azurerm_resource_group.rg[0]" {
		t.Errorf("endereço = %q (carimbo de tempo atrapalhou?)", f.Details["address"])
	}
	var heimdallImport string
	for _, c := range f.Commands {
		if strings.HasPrefix(c, "heimdall terraform import") {
			heimdallImport = c
		}
	}
	if !strings.Contains(heimdallImport, "--key dev/app.tfstate") {
		t.Errorf("comandos = %v", f.Commands)
	}

	// Checkout não é lido: o init, mais próximo, já trouxe o backend.
	for _, id := range src.fetched {
		if id == 3 {
			t.Errorf("log do checkout não precisava ser baixado: %v", src.fetched)
		}
	}

	// O job que falhou por causa da task não se repete; o que caiu por
	// timeout, sem log, aparece com a mensagem de erro e sem o aviso.
	if len(run.FailedWithoutLog) != 1 {
		t.Fatalf("sem log = %+v", run.FailedWithoutLog)
	}
	nl := run.FailedWithoutLog[0]
	if nl.Name != "Testes lentos" || len(nl.Issues) != 1 || !strings.Contains(nl.Issues[0], "maximum time") {
		t.Errorf("sem log = %+v", nl)
	}

	if run.ErrorCount() != 1 {
		t.Errorf("ErrorCount = %d", run.ErrorCount())
	}
}

func TestDiagnoseRunSemFalha(t *testing.T) {
	src := &fakeBuilds{
		build:   azure.Build{ID: 1, Status: "completed", Result: "succeeded"},
		records: []azure.TimelineRecord{{ID: "t", Type: "Task", Name: "ok", Result: "succeeded", Log: &azure.LogRef{ID: 1}}},
	}

	run, err := DiagnoseRun(context.Background(), src, 1)
	if err != nil {
		t.Fatalf("DiagnoseRun: %v", err)
	}
	if len(run.FailedTasks) != 0 || len(run.FailedWithoutLog) != 0 || len(src.fetched) != 0 {
		t.Errorf("nada deveria ser diagnosticado: %+v, logs %v", run, src.fetched)
	}

	var out strings.Builder
	if err := WriteRunReport(&out, run); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Nenhuma task falhou") {
		t.Errorf("relatório:\n%s", out.String())
	}
}

func TestWriteRunReportEMarkdown(t *testing.T) {
	run, err := DiagnoseRun(context.Background(), execucaoQueFalhou(), 123)
	if err != nil {
		t.Fatal(err)
	}
	run.Project = "https://dev.azure.com/minhaorg/MeuProjeto"

	var text strings.Builder
	if err := WriteRunReport(&text, run); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Execução: infra-app #20261013.4 (buildId 123)",
		"resultado: falhou",
		"=== Task que falhou: Terraform Apply  (job Terraform)",
		`backend lido do log da task anterior "Terraform Init"`,
		"Backend da execução: stexemplo/meutime/dev/app.tfstate",
		"[Job] Testes lentos",
	} {
		if !strings.Contains(text.String(), want) {
			t.Errorf("texto não contém %q:\n%s", want, text.String())
		}
	}

	var md strings.Builder
	if err := WriteRunMarkdown(&md, run); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"## heimdall: diagnóstico de infra-app #20261013.4 (buildId 123)",
		"### Task que falhou: Terraform Apply",
		"`resource-already-exists`",
		"~~~sh\n",
		"--key dev/app.tfstate",
		"### Falharam sem log próprio (1)",
	} {
		if !strings.Contains(md.String(), want) {
			t.Errorf("markdown não contém %q:\n%s", want, md.String())
		}
	}
}

func TestStripTimestamp(t *testing.T) {
	cases := map[string]string{
		"2026-10-13T12:00:00.1234567Z │   with azurerm_x.y,": "│   with azurerm_x.y,",
		"2026-10-13T12:00:00Z texto":                         "texto",
		"sem carimbo":                                        "sem carimbo",
		// Só um espaço sai: a indentação depois é do próprio log.
		"2026-10-13T12:00:00.1Z   with a.b,": "  with a.b,",
	}
	for in, want := range cases {
		if got := stripTimestamp(in); got != want {
			t.Errorf("stripTimestamp(%q) = %q, quero %q", in, got, want)
		}
	}
}

// O "Download logs" do portal também carimba as linhas: o --log precisa
// reconhecer o endereço do mesmo jeito.
func TestDiagnoseLogComCarimbo(t *testing.T) {
	d, err := Diagnose(strings.NewReader(logDoInit+logDoApply), "baixado")
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Findings) != 1 || d.Findings[0].Details["address"] != "azurerm_resource_group.rg[0]" {
		t.Errorf("achados = %+v", d.Findings)
	}
	if !d.Backend.Complete() {
		t.Errorf("backend = %+v", d.Backend)
	}
}

// Log de agente Windows vem em CRLF: o \r não pode sobrar no fim da linha.
func TestDiagnoseLogCRLF(t *testing.T) {
	crlf := strings.ReplaceAll(logDoInit+logDoApply, "\n", "\r\n")
	d, err := Diagnose(strings.NewReader(crlf), "crlf")
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Findings) != 1 || d.Findings[0].Details["address"] != "azurerm_resource_group.rg[0]" {
		t.Errorf("achados = %+v", d.Findings)
	}
	if d.Backend.Key != "dev/app.tfstate" {
		t.Errorf("backend = %+v", d.Backend)
	}
}
