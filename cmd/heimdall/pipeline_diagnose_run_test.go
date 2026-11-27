package main

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	azurex "github.com/cadiguni/heimdall-devops-core/internal/azure"
)

type fakeBuildReader struct{}

func (fakeBuildReader) GetBuild(context.Context, int) (azurex.Build, error) {
	return azurex.Build{ID: 42, BuildNumber: "7", Status: "completed", Result: "failed",
		Definition: azurex.DefinitionRef{Name: "infra"}}, nil
}

func (fakeBuildReader) GetBuildTimeline(context.Context, int) ([]azurex.TimelineRecord, error) {
	return []azurex.TimelineRecord{
		{ID: "j", Type: "Job", Name: "Terraform", Result: "failed"},
		{ID: "t", ParentID: "j", Type: "Task", Name: "Plan", Order: 2, Result: "failed", Log: &azurex.LogRef{ID: 9}},
	}, nil
}

func (fakeBuildReader) GetBuildLog(context.Context, int, int) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader(
		`2026-10-13T12:00:00.0000000Z ╷` + "\n" +
			`2026-10-13T12:00:00.0000000Z │ Error: A variable named "ambiente" was assigned on the command line, but the root module does not declare a variable of that name.` + "\n",
	)), nil
}

// comBuildsFake troca o Azure DevOps pelo fake e registra contra o que o
// comando pediu para conectar.
func comBuildsFake(t *testing.T) *[2]string {
	t.Helper()
	var alvo [2]string
	orig := newBuildReader
	newBuildReader = func(org, project string) (azurex.BuildReader, string, error) {
		alvo = [2]string{org, project}
		return fakeBuildReader{}, "https://dev.azure.com/" + org + "/" + project, nil
	}
	t.Cleanup(func() { newBuildReader = orig })
	return &alvo
}

func TestDiagnosePorURL(t *testing.T) {
	alvo := comBuildsFake(t)

	out, err := runCLI(t, "", "pipeline", "diagnose",
		"--url", "https://dev.azure.com/minhaorg/Meu%20Projeto/_build/results?buildId=42&view=logs")
	if err != nil {
		t.Fatalf("erro = %v\n%s", err, out)
	}

	if *alvo != [2]string{"minhaorg", "Meu Projeto"} {
		t.Errorf("conectou em %v", *alvo)
	}
	for _, want := range []string{
		"Projeto: https://dev.azure.com/minhaorg/Meu Projeto",
		"Execução: infra #7 (buildId 42)",
		"=== Task que falhou: Plan  (job Terraform)",
		"undeclared-variable",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("saída não contém %q:\n%s", want, out)
		}
	}
}

func TestDiagnosePorRunFailOnFindingsEMarkdown(t *testing.T) {
	comBuildsFake(t)

	out, err := runCLI(t, "", "pipeline", "diagnose",
		"--run", "42", "--org", "o", "--project", "p", "-o", "markdown", "--fail-on-findings")

	var exitErr *exitError
	if !errors.As(err, &exitErr) || exitErr.code != exitCodeBlocked {
		t.Fatalf("erro = %v, quero código %d", err, exitCodeBlocked)
	}
	if !strings.Contains(out, "### Task que falhou: Plan") {
		t.Errorf("markdown:\n%s", out)
	}
}

func TestDiagnoseOrigemDoLog(t *testing.T) {
	comBuildsFake(t)

	cases := []struct {
		name string
		args []string
		want string
	}{
		{"nenhuma origem", nil, "exatamente uma origem"},
		{"duas origens", []string{"--log", "x.log", "--run", "1"}, "exatamente uma origem"},
		{"run sem projeto", []string{"--run", "1"}, "--org"},
		{"flag contradiz o link", []string{"--url", "https://dev.azure.com/a/b/_build/results?buildId=1", "--org", "outra"}, "contradiz"},
		{"link de release", []string{"--url", "https://dev.azure.com/a/b/_releaseProgress?releaseId=1"}, "não é de uma execução"},
		{"formato inválido", []string{"--run", "1", "-o", "yaml"}, "formato de saída inválido"},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			args := append([]string{"pipeline", "diagnose"}, c.args...)
			_, err := runCLI(t, "", args...)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("erro = %v, quero algo com %q", err, c.want)
			}
		})
	}
}
