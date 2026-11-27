package azure

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

const respostaDeBuild = `{
  "id": 123,
  "buildNumber": "20261013.4",
  "status": "completed",
  "result": "failed",
  "sourceBranch": "refs/heads/main",
  "definition": {"id": 9, "name": "infra-app"}
}`

const respostaDeTimeline = `{
  "records": [
    {"id": "s1", "parentId": null, "type": "Stage", "name": "Deploy", "order": 1, "state": "completed", "result": "failed", "log": null, "issues": null},
    {"id": "t1", "parentId": "j1", "type": "Task", "name": "Terraform Apply", "order": 5, "state": "completed", "result": "failed",
     "log": {"id": 17, "url": "https://x"}, "issues": [{"type": "error", "message": "exit code 1"}]}
  ]
}`

func TestGetBuild(t *testing.T) {
	transport := &fakeTransport{bodies: []string{respostaDeBuild}}

	b, err := clienteDevOpsFake(t, transport).GetBuild(context.Background(), 123)
	if err != nil {
		t.Fatalf("GetBuild: %v", err)
	}
	if b.Definition.Name != "infra-app" || b.BuildNumber != "20261013.4" || b.Result != "failed" {
		t.Errorf("build = %+v", b)
	}

	got := transport.requests[0].URL.String()
	if !strings.HasPrefix(got, "https://dev.azure.com/minhaorg/MeuProjeto/_apis/build/builds/123?") {
		t.Errorf("URL = %s", got)
	}
}

func TestGetBuildTimelineDecodificaNulos(t *testing.T) {
	transport := &fakeTransport{bodies: []string{respostaDeTimeline}}

	recs, err := clienteDevOpsFake(t, transport).GetBuildTimeline(context.Background(), 123)
	if err != nil {
		t.Fatalf("GetBuildTimeline: %v", err)
	}
	if len(recs) != 2 {
		t.Fatalf("registros = %d, quero 2", len(recs))
	}
	if recs[0].ParentID != "" || recs[0].Log != nil {
		t.Errorf("stage sem pai e sem log deveria decodificar vazio: %+v", recs[0])
	}
	if recs[1].Log == nil || recs[1].Log.ID != 17 || recs[1].Issues[0].Type != "error" {
		t.Errorf("task = %+v", recs[1])
	}
	if !strings.Contains(transport.requests[0].URL.Path, "/builds/123/timeline") {
		t.Errorf("caminho = %s", transport.requests[0].URL.Path)
	}
}

func TestGetBuildLogPedeTexto(t *testing.T) {
	transport := &fakeTransport{bodies: []string{"linha 1\nlinha 2\n"}}

	body, err := clienteDevOpsFake(t, transport).GetBuildLog(context.Background(), 123, 17)
	if err != nil {
		t.Fatalf("GetBuildLog: %v", err)
	}
	defer body.Close()

	text, _ := io.ReadAll(body)
	if string(text) != "linha 1\nlinha 2\n" {
		t.Errorf("corpo = %q", text)
	}

	req := transport.requests[0]
	if req.Header.Get("Accept") != "text/plain" {
		t.Errorf("Accept = %q", req.Header.Get("Accept"))
	}
	if !strings.HasSuffix(req.URL.Path, "/builds/123/logs/17") {
		t.Errorf("caminho = %s", req.URL.Path)
	}
}

// Um build que não existe não pode virar "projeto não encontrado": a pessoa
// iria conferir o nome do projeto, que está certo.
func TestGetBuild404DizQueAExecucaoNaoExiste(t *testing.T) {
	transport := &fakeTransport{status: http.StatusNotFound}

	_, err := clienteDevOpsFake(t, transport).GetBuild(context.Background(), 999)
	if err == nil || !strings.Contains(err.Error(), "execução 999 não encontrada") {
		t.Errorf("erro = %v", err)
	}
}

func TestGetBuild203NaoViraBuildVazio(t *testing.T) {
	transport := &fakeTransport{status: http.StatusNonAuthoritativeInfo, bodies: []string{"<html>login</html>"}}

	_, err := clienteDevOpsFake(t, transport).GetBuild(context.Background(), 1)
	if err == nil || !strings.Contains(err.Error(), "página de login") {
		t.Errorf("erro = %v", err)
	}
}

func TestPipelineJobToken(t *testing.T) {
	env := func(vars map[string]string) func(string) string {
		return func(k string) string { return vars[k] }
	}

	cases := []struct {
		name string
		vars map[string]string
		ok   bool
	}{
		{"dentro da pipeline com token mapeado", map[string]string{"TF_BUILD": "True", "SYSTEM_ACCESSTOKEN": "tk"}, true},
		{"dentro da pipeline sem mapear o token", map[string]string{"TF_BUILD": "True"}, false},
		// Token esquecido no shell local não troca a identidade em silêncio.
		{"token fora da pipeline", map[string]string{"SYSTEM_ACCESSTOKEN": "tk"}, false},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			token, ok := pipelineJobToken(env(c.vars))
			if ok != c.ok {
				t.Fatalf("ok = %v, quero %v", ok, c.ok)
			}
			if ok && token != "tk" {
				t.Errorf("token = %q", token)
			}
		})
	}
}
