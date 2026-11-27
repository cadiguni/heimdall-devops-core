package pipeline

import (
	"fmt"
	"io"
	"strings"
)

// resultLabel traduz o resultado da execução. O JSON mantém o identificador da
// API; a tradução é só de renderização.
func resultLabel(status, result string) string {
	switch result {
	case "failed":
		return "falhou"
	case "succeeded":
		return "sucesso"
	case "partiallySucceeded":
		return "sucesso parcial"
	case "canceled":
		return "cancelada"
	case "":
		if status == "inProgress" || status == "notStarted" {
			return "em andamento"
		}
		return "?"
	default:
		return result
	}
}

func (r *RunDiagnosis) title() string {
	name := r.Definition
	if name == "" {
		name = "execução"
	}
	if r.BuildNumber != "" {
		name += " #" + r.BuildNumber
	}
	return fmt.Sprintf("%s (buildId %d)", name, r.BuildID)
}

func (r *RunDiagnosis) inProgress() bool {
	return r.Result == "" && (r.Status == "inProgress" || r.Status == "notStarted")
}

func placementLabel(stage, job string) string {
	var parts []string
	if stage != "" {
		parts = append(parts, "stage "+stage)
	}
	if job != "" {
		parts = append(parts, "job "+job)
	}
	return strings.Join(parts, " / ")
}

// WriteRunReport escreve o diagnóstico de uma execução em texto.
func WriteRunReport(w io.Writer, r *RunDiagnosis) error {
	var b strings.Builder

	if r.Project != "" {
		fmt.Fprintf(&b, "Projeto: %s\n", r.Project)
	}
	fmt.Fprintf(&b, "Execução: %s\n", r.title())
	if r.Branch != "" {
		fmt.Fprintf(&b, "  branch: %s\n", r.Branch)
	}
	fmt.Fprintf(&b, "  resultado: %s\n", resultLabel(r.Status, r.Result))
	if r.inProgress() {
		b.WriteString("  (ainda em andamento: o que falhar depois deste ponto não está aqui)\n")
	}

	if len(r.FailedTasks) == 0 && len(r.FailedWithoutLog) == 0 {
		b.WriteString("\nNenhuma task falhou nesta execução.\n")
		_, err := io.WriteString(w, b.String())
		return err
	}

	if _, err := io.WriteString(w, b.String()); err != nil {
		return err
	}

	for _, t := range r.FailedTasks {
		header := fmt.Sprintf("\n=== Task que falhou: %s", t.Task)
		if p := placementLabel(t.Stage, t.Job); p != "" {
			header += "  (" + p + ")"
		}
		if _, err := fmt.Fprintln(w, header); err != nil {
			return err
		}
		if t.BackendFrom != "" {
			if _, err := fmt.Fprintf(w, "(backend lido do log da task anterior %q)\n", t.BackendFrom); err != nil {
				return err
			}
		}
		if err := WriteReport(w, t.Diagnosis); err != nil {
			return err
		}
	}

	if len(r.FailedWithoutLog) > 0 {
		if _, err := fmt.Fprintf(w, "\nFalharam sem log próprio (%d) — o que o Azure DevOps registrou:\n", len(r.FailedWithoutLog)); err != nil {
			return err
		}
		for _, f := range r.FailedWithoutLog {
			line := fmt.Sprintf("  [%s] %s", f.Type, f.Name)
			if p := placementLabel(f.Stage, f.Job); p != "" {
				line += "  (" + p + ")"
			}
			if _, err := fmt.Fprintln(w, line); err != nil {
				return err
			}
			if len(f.Issues) == 0 {
				if _, err := fmt.Fprintln(w, "    (nenhuma mensagem de erro registrada)"); err != nil {
					return err
				}
			}
			for _, msg := range f.Issues {
				if _, err := fmt.Fprintf(w, "    erro: %s\n", truncate(msg, evidenceMaxLen)); err != nil {
					return err
				}
			}
		}
	}

	return nil
}

// WriteRunMarkdown escreve o diagnóstico de uma execução em Markdown, no
// formato que o '##vso[task.uploadsummary]' publica na página da execução.
func WriteRunMarkdown(w io.Writer, r *RunDiagnosis) error {
	var b strings.Builder

	fmt.Fprintf(&b, "## heimdall: diagnóstico de %s\n\n", r.title())
	fmt.Fprintf(&b, "Resultado: **%s**", resultLabel(r.Status, r.Result))
	if r.Branch != "" {
		fmt.Fprintf(&b, " · branch `%s`", r.Branch)
	}
	b.WriteString("\n")
	if r.inProgress() {
		b.WriteString("\n_Execução ainda em andamento: o que falhar depois deste ponto não está aqui._\n")
	}

	if len(r.FailedTasks) == 0 && len(r.FailedWithoutLog) == 0 {
		b.WriteString("\nNenhuma task falhou nesta execução.\n")
	}

	for _, t := range r.FailedTasks {
		fmt.Fprintf(&b, "\n### Task que falhou: %s\n\n", t.Task)
		if p := placementLabel(t.Stage, t.Job); p != "" {
			fmt.Fprintf(&b, "_%s · log %d_\n\n", p, t.LogID)
		}
		writeDiagnosisMarkdown(&b, t.Diagnosis, t.BackendFrom)
	}

	if len(r.FailedWithoutLog) > 0 {
		fmt.Fprintf(&b, "\n### Falharam sem log próprio (%d)\n\n", len(r.FailedWithoutLog))
		for _, f := range r.FailedWithoutLog {
			fmt.Fprintf(&b, "- **%s** %s", f.Type, f.Name)
			if p := placementLabel(f.Stage, f.Job); p != "" {
				fmt.Fprintf(&b, " _(%s)_", p)
			}
			b.WriteString("\n")
			for _, msg := range f.Issues {
				fmt.Fprintf(&b, "  - %s\n", truncate(oneLine(msg), evidenceMaxLen))
			}
		}
	}

	_, err := io.WriteString(w, b.String())
	return err
}

// WriteMarkdown escreve o diagnóstico de um log avulso em Markdown.
func WriteMarkdown(w io.Writer, d *Diagnosis) error {
	var b strings.Builder
	b.WriteString("## heimdall: diagnóstico de log\n\n")
	if d.Source != "" {
		fmt.Fprintf(&b, "_%s (%d linhas)_\n\n", d.Source, d.LinesScanned)
	}
	writeDiagnosisMarkdown(&b, d, "")
	_, err := io.WriteString(w, b.String())
	return err
}

func writeDiagnosisMarkdown(b *strings.Builder, d *Diagnosis, backendFrom string) {
	if d.Backend != (Backend{}) {
		fmt.Fprintf(b, "Backend da execução: `%s/%s/%s`",
			valorOuInterrogacao(d.Backend.Account), valorOuInterrogacao(d.Backend.Container), valorOuInterrogacao(d.Backend.Key))
		if backendFrom != "" {
			fmt.Fprintf(b, " (lido da task %q)", backendFrom)
		}
		b.WriteString("\n\n")
	}

	if !d.HasFindings() {
		b.WriteString("Nenhuma falha conhecida reconhecida neste log. Isso não quer dizer que está " +
			"tudo bem: quer dizer que o padrão não está no catálogo.\n")
		return
	}

	for _, g := range groupFindings(d.Findings) {
		sig := g.signature
		fmt.Fprintf(b, "#### [%s] %s (`%s`)\n\n", severityLabel(sig.Severity), sig.Title, sig.Signature)
		fmt.Fprintf(b, "- **Causa:** %s\n", sig.Cause)
		fmt.Fprintf(b, "- **O que fazer:** %s\n\n", sig.Action)

		fmt.Fprintf(b, "Ocorrências (%d):\n\n~~~text\n", len(g.findings))
		for _, f := range g.findings {
			fmt.Fprintf(b, "linha %d: %s\n", f.Line, truncate(f.Evidence, evidenceMaxLen))
			if detail := formatDetails(f.Details); detail != "" {
				fmt.Fprintf(b, "  %s\n", detail)
			}
		}
		b.WriteString("~~~\n\n")

		if commands := uniqueCommands(g); len(commands) > 0 {
			b.WriteString("Comandos sugeridos (confira antes de rodar):\n\n~~~sh\n")
			for _, c := range commands {
				b.WriteString(c + "\n")
			}
			b.WriteString("~~~\n\n")
		}
	}
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
