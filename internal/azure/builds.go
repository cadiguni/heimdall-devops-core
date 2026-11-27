package azure

import (
	"context"
	"fmt"
	"io"
	"net/url"
)

// Build é uma execução de pipeline, reduzida ao que identifica a execução no
// relatório.
type Build struct {
	ID           int           `json:"id"`
	BuildNumber  string        `json:"buildNumber"`
	Status       string        `json:"status"`
	Result       string        `json:"result"`
	SourceBranch string        `json:"sourceBranch"`
	Definition   DefinitionRef `json:"definition"`
}

// DefinitionRef é a pipeline (definição) a que a execução pertence.
type DefinitionRef struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

// TimelineRecord é um nó da árvore de execução: Stage, Phase, Job, Task ou
// Checkpoint, ligados por ParentID.
//
// Result vem vazio enquanto o nó não terminou. Log é nil quando o nó não tem
// log próprio — o caso de uma task que falhou antes de começar, ou de um job
// que caiu por timeout ou agente perdido.
type TimelineRecord struct {
	ID       string  `json:"id"`
	ParentID string  `json:"parentId"`
	Type     string  `json:"type"`
	Name     string  `json:"name"`
	Order    int     `json:"order"`
	State    string  `json:"state"`
	Result   string  `json:"result"`
	Log      *LogRef `json:"log"`
	Issues   []Issue `json:"issues"`
}

// LogRef aponta o log de um nó da timeline.
type LogRef struct {
	ID int `json:"id"`
}

// Issue é um erro ou aviso que o Azure DevOps registrou num nó — o mesmo texto
// que a página da execução mostra no topo.
type Issue struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}

// BuildReader lê uma execução, a árvore dela e os logs.
type BuildReader interface {
	GetBuild(ctx context.Context, buildID int) (Build, error)
	GetBuildTimeline(ctx context.Context, buildID int) ([]TimelineRecord, error)
	GetBuildLog(ctx context.Context, buildID, logID int) (io.ReadCloser, error)
}

func (c *DevOpsClient) buildsURL(buildID int, suffix string) string {
	return fmt.Sprintf("%s/%s/%s/_apis/build/builds/%d%s?api-version=%s",
		c.baseURL, url.PathEscape(c.organization), url.PathEscape(c.project), buildID, suffix, devOpsAPIVersion)
}

func (c *DevOpsClient) buildNotFound(buildID int) string {
	return fmt.Sprintf("execução %d não encontrada em %s", buildID, c.ProjectURL())
}

// GetBuild lê os dados de uma execução.
func (c *DevOpsClient) GetBuild(ctx context.Context, buildID int) (Build, error) {
	resp, err := c.get(ctx, c.buildsURL(buildID, ""), "application/json", c.buildNotFound(buildID))
	if err != nil {
		return Build{}, err
	}
	defer resp.Body.Close()

	var b Build
	if err := decodeJSON(resp.Body, &b, c.ProjectURL()); err != nil {
		return Build{}, err
	}
	return b, nil
}

// GetBuildTimeline lê a árvore da execução. Sem tentativa explícita, a API
// devolve a mais recente — que é a que quem pede o diagnóstico está olhando.
func (c *DevOpsClient) GetBuildTimeline(ctx context.Context, buildID int) ([]TimelineRecord, error) {
	resp, err := c.get(ctx, c.buildsURL(buildID, "/timeline"), "application/json", c.buildNotFound(buildID))
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	var payload struct {
		Records []TimelineRecord `json:"records"`
	}
	if err := decodeJSON(resp.Body, &payload, c.ProjectURL()); err != nil {
		return nil, err
	}
	return payload.Records, nil
}

// GetBuildLog abre um log da execução como texto. Quem chama fecha.
func (c *DevOpsClient) GetBuildLog(ctx context.Context, buildID, logID int) (io.ReadCloser, error) {
	resp, err := c.get(ctx, c.buildsURL(buildID, fmt.Sprintf("/logs/%d", logID)), "text/plain",
		fmt.Sprintf("log %d da execução %d não encontrado em %s", logID, buildID, c.ProjectURL()))
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}
