package pipeline

import (
	"context"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/cadiguni/heimdall-devops-core/internal/azure"
)

// BuildRef identifica uma execução de pipeline.
type BuildRef struct {
	Org     string
	Project string
	BuildID int
}

// ParseBuildURL extrai organização, projeto e execução do link que o portal
// mostra na barra de endereço, nos dois formatos de host que existem:
//
//	https://dev.azure.com/{org}/{projeto}/_build/results?buildId=123
//	https://{org}.visualstudio.com/{projeto}/_build/results?buildId=123
//
// O que vier depois do buildId (view=logs, j=, t=) é ignorado: o diagnóstico
// acha a task que falhou pela timeline, não pelo link.
func ParseBuildURL(raw string) (BuildRef, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return BuildRef{}, fmt.Errorf("link de execução inválido: %q", raw)
	}

	var segs []string
	for _, s := range strings.Split(strings.Trim(u.EscapedPath(), "/"), "/") {
		dec, err := url.PathUnescape(s)
		if err != nil {
			return BuildRef{}, fmt.Errorf("link de execução inválido: %q", raw)
		}
		segs = append(segs, dec)
	}

	host := strings.ToLower(u.Hostname())
	var ref BuildRef
	switch {
	case host == "dev.azure.com":
		if len(segs) < 3 {
			return BuildRef{}, fmt.Errorf("link sem organização e projeto: %q", raw)
		}
		ref.Org, ref.Project, segs = segs[0], segs[1], segs[2:]
	case strings.HasSuffix(host, ".visualstudio.com"):
		if len(segs) < 2 {
			return BuildRef{}, fmt.Errorf("link sem projeto: %q", raw)
		}
		ref.Org = strings.TrimSuffix(host, ".visualstudio.com")
		ref.Project, segs = segs[0], segs[1:]
	default:
		return BuildRef{}, fmt.Errorf("link não é do Azure DevOps (dev.azure.com ou *.visualstudio.com): %q", raw)
	}

	if len(segs) == 0 || segs[0] != "_build" {
		// Release clássico (_releaseProgress) tem outra API e outro modelo de
		// log; melhor recusar claro do que diagnosticar a coisa errada.
		return BuildRef{}, fmt.Errorf("link não é de uma execução de pipeline (esperava .../_build/results?buildId=N): %q", raw)
	}

	id, err := strconv.Atoi(u.Query().Get("buildId"))
	if err != nil || id <= 0 {
		return BuildRef{}, fmt.Errorf("link sem buildId válido: %q", raw)
	}
	ref.BuildID = id

	return ref, nil
}

// RunDiagnosis é o diagnóstico de uma execução inteira: um Diagnosis por task
// que falhou, e o que falhou sem ter log para ler.
type RunDiagnosis struct {
	Project     string `json:"project,omitempty"`
	BuildID     int    `json:"build_id"`
	BuildNumber string `json:"build_number,omitempty"`
	Definition  string `json:"definition,omitempty"`
	Branch      string `json:"branch,omitempty"`
	Status      string `json:"status,omitempty"`
	Result      string `json:"result,omitempty"`

	FailedTasks []TaskDiagnosis `json:"failed_tasks"`

	// FailedWithoutLog são nós que falharam sem log próprio para varrer:
	// timeout de job, agente perdido, task que nem começou. A única coisa que
	// existe deles é o que o Azure DevOps registrou como issue.
	FailedWithoutLog []FailedRecord `json:"failed_without_log,omitempty"`
}

// TaskDiagnosis é o diagnóstico do log de uma task que falhou.
type TaskDiagnosis struct {
	Task  string `json:"task"`
	Stage string `json:"stage,omitempty"`
	Job   string `json:"job,omitempty"`
	LogID int    `json:"log_id"`

	// BackendFrom é a task de onde o backend veio quando não estava no log da
	// própria task — o caso normal: o init roda numa task, o plan em outra.
	BackendFrom string `json:"backend_from,omitempty"`

	Diagnosis *Diagnosis `json:"diagnosis"`
}

// FailedRecord é um nó que falhou sem log.
type FailedRecord struct {
	Type   string   `json:"type"`
	Name   string   `json:"name"`
	Stage  string   `json:"stage,omitempty"`
	Job    string   `json:"job,omitempty"`
	Issues []string `json:"issues,omitempty"`
}

// ErrorCount soma os achados de erro de todas as tasks.
func (r *RunDiagnosis) ErrorCount() int {
	n := 0
	for _, t := range r.FailedTasks {
		n += len(t.Diagnosis.Errors())
	}
	return n
}

const recordTask = "Task"

// DiagnoseRun lê a timeline de uma execução, baixa o log de cada task que
// falhou e roda o catálogo de assinaturas nele.
//
// Só o log da task que falhou é varrido, não o da execução inteira: um aviso
// de depreciação numa task que passou não é a causa de nada, e o número de
// linha precisa apontar para um log que a pessoa consegue abrir.
//
// A exceção é o backend. O init roda numa task e o plan/apply que quebra roda
// em outra, então o log da task que falhou quase nunca traz o -backend-config.
// Quando falta, as tasks anteriores do mesmo job são lidas só para extraí-lo —
// sem isso o comando de import sairia sem destino.
func DiagnoseRun(ctx context.Context, src azure.BuildReader, buildID int) (*RunDiagnosis, error) {
	build, err := src.GetBuild(ctx, buildID)
	if err != nil {
		return nil, err
	}

	records, err := src.GetBuildTimeline(ctx, buildID)
	if err != nil {
		return nil, err
	}

	run := &RunDiagnosis{
		BuildID:     buildID,
		BuildNumber: build.BuildNumber,
		Definition:  build.Definition.Name,
		Branch:      strings.TrimPrefix(build.SourceBranch, "refs/heads/"),
		Status:      build.Status,
		Result:      build.Result,
		FailedTasks: []TaskDiagnosis{},
	}

	tree := newTimeline(records)

	for _, rec := range tree.failed() {
		stage, job := tree.placement(rec)

		if rec.Type != recordTask || rec.Log == nil {
			if rec.Type != recordTask && tree.hasFailedChild(rec) {
				// O job falhou porque uma task dele falhou (ou o stage porque
				// um job falhou): quem explica é o nó de baixo, e repetir o de
				// cima só dobraria o relatório.
				continue
			}
			run.FailedWithoutLog = append(run.FailedWithoutLog, FailedRecord{
				Type:   rec.Type,
				Name:   rec.Name,
				Stage:  stage,
				Job:    job,
				Issues: errorIssues(rec),
			})
			continue
		}

		lines, err := fetchLog(ctx, src, buildID, rec.Log.ID)
		if err != nil {
			return nil, fmt.Errorf("task %q: %w", rec.Name, err)
		}

		td := TaskDiagnosis{
			Task:      rec.Name,
			Stage:     stage,
			Job:       job,
			LogID:     rec.Log.ID,
			Diagnosis: diagnoseLines(lines, fmt.Sprintf("execução %d, log %d (%s)", buildID, rec.Log.ID, rec.Name)),
		}

		if !td.Diagnosis.Backend.Complete() {
			from, err := backendFromSiblings(ctx, src, buildID, tree, rec, td.Diagnosis)
			if err != nil {
				return nil, err
			}
			td.BackendFrom = from
		}

		run.FailedTasks = append(run.FailedTasks, td)
	}

	return run, nil
}

// backendFromSiblings completa o backend do diagnóstico com o que as tasks
// anteriores do mesmo job imprimiram, da mais próxima para a mais distante.
//
// Para na primeira task que traz algum -backend-config: misturar campos de
// dois inits diferentes montaria um state que não existe.
func backendFromSiblings(ctx context.Context, src azure.BuildReader, buildID int,
	tree *timeline, failed azure.TimelineRecord, d *Diagnosis) (string, error) {

	for _, sib := range tree.earlierSiblings(failed) {
		lines, err := fetchLog(ctx, src, buildID, sib.Log.ID)
		if err != nil {
			return "", fmt.Errorf("task %q: %w", sib.Name, err)
		}

		found := ExtractBackend(lines)
		if found == (Backend{}) {
			continue
		}

		if d.Backend.Account == "" {
			d.Backend.Account = found.Account
		}
		if d.Backend.Container == "" {
			d.Backend.Container = found.Container
		}
		if d.Backend.Key == "" {
			d.Backend.Key = found.Key
		}
		applyBackendToCommands(d.Findings, d.Backend)
		return sib.Name, nil
	}
	return "", nil
}

func fetchLog(ctx context.Context, src azure.BuildReader, buildID, logID int) ([]string, error) {
	body, err := src.GetBuildLog(ctx, buildID, logID)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	return readLines(body)
}

func errorIssues(rec azure.TimelineRecord) []string {
	var msgs []string
	for _, is := range rec.Issues {
		if is.Type == "error" {
			msgs = append(msgs, is.Message)
		}
	}
	return msgs
}

// timeline indexa os nós da execução para subir de task a job e stage.
type timeline struct {
	byID     map[string]azure.TimelineRecord
	children map[string][]azure.TimelineRecord
	records  []azure.TimelineRecord
}

func newTimeline(records []azure.TimelineRecord) *timeline {
	t := &timeline{
		byID:     map[string]azure.TimelineRecord{},
		children: map[string][]azure.TimelineRecord{},
		records:  records,
	}
	for _, r := range records {
		t.byID[r.ID] = r
		t.children[r.ParentID] = append(t.children[r.ParentID], r)
	}
	return t
}

// ancestors devolve a cadeia da raiz até o próprio nó.
func (t *timeline) ancestors(r azure.TimelineRecord) []azure.TimelineRecord {
	chain := []azure.TimelineRecord{r}
	seen := map[string]bool{r.ID: true}
	for cur := r; cur.ParentID != ""; {
		parent, ok := t.byID[cur.ParentID]
		if !ok || seen[parent.ID] {
			break
		}
		seen[parent.ID] = true
		chain = append([]azure.TimelineRecord{parent}, chain...)
		cur = parent
	}
	return chain
}

// placement diz em que stage e job o nó está. O stage implícito de um YAML
// sem stages se chama "__default" e não significa nada para quem lê.
func (t *timeline) placement(r azure.TimelineRecord) (stage, job string) {
	for _, a := range t.ancestors(r) {
		if a.ID == r.ID {
			continue
		}
		switch a.Type {
		case "Stage":
			if !strings.HasPrefix(a.Name, "__default") {
				stage = a.Name
			}
		case "Job":
			job = a.Name
		}
	}
	return stage, job
}

// failed devolve os nós que falharam na ordem em que aparecem na execução.
func (t *timeline) failed() []azure.TimelineRecord {
	var out []azure.TimelineRecord
	for _, r := range t.records {
		if r.Result == "failed" {
			out = append(out, r)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		return lessPath(t.orderPath(out[i]), t.orderPath(out[j]))
	})
	return out
}

func (t *timeline) orderPath(r azure.TimelineRecord) []int {
	var path []int
	for _, a := range t.ancestors(r) {
		path = append(path, a.Order)
	}
	return path
}

func lessPath(a, b []int) bool {
	for i := 0; i < len(a) && i < len(b); i++ {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return len(a) < len(b)
}

func (t *timeline) hasFailedChild(r azure.TimelineRecord) bool {
	for _, c := range t.children[r.ID] {
		if c.Result == "failed" {
			return true
		}
	}
	return false
}

// earlierSiblings são as tasks com log do mesmo job que rodaram antes,
// da mais próxima para a mais distante.
func (t *timeline) earlierSiblings(r azure.TimelineRecord) []azure.TimelineRecord {
	var sibs []azure.TimelineRecord
	for _, s := range t.children[r.ParentID] {
		if s.Type == recordTask && s.ID != r.ID && s.Order < r.Order && s.Log != nil {
			sibs = append(sibs, s)
		}
	}
	sort.Slice(sibs, func(i, j int) bool { return sibs[i].Order > sibs[j].Order })
	return sibs
}
