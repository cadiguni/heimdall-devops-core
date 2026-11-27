package netcheck

import (
	"fmt"
	"io"
	"strings"
)

// Report é o resultado de uma rodada, com o que identifica de onde ela rodou.
type Report struct {
	// Profile é o perfil usado, ou vazio quando só houve --check.
	Profile string `json:"profile,omitempty"`

	// Origin é a máquina de onde as checagens partiram. Rede é relativa: o
	// mesmo alvo responde do agente da pipeline e não do notebook, e o
	// relatório sem a origem não serve para comparar.
	Origin string `json:"origin"`

	Results []Result `json:"results"`
}

// Counts soma os resultados por veredito.
func (r *Report) Counts() (ok, warn, failed int) {
	for _, res := range r.Results {
		switch res.Status {
		case StatusOK:
			ok++
		case StatusWarn:
			warn++
		case StatusFail:
			failed++
		}
	}
	return ok, warn, failed
}

func statusLabel(s Status) string {
	switch s {
	case StatusOK:
		return "ok"
	case StatusWarn:
		return "aviso"
	case StatusFail:
		return "FALHA"
	default:
		return string(s)
	}
}

// WriteReport escreve o relatório em texto, uma linha por checagem, na ordem
// do perfil. Com verbose, cada checagem com certificado mostra a cadeia que o
// servidor enviou, e o http mostra os redirecionamentos.
func WriteReport(w io.Writer, r *Report, verbose bool) error {
	var b strings.Builder

	if r.Profile != "" {
		fmt.Fprintf(&b, "Perfil: %s\n", r.Profile)
	}
	fmt.Fprintf(&b, "Origem: %s (%d checagens em paralelo)\n\n", r.Origin, len(r.Results))

	targetWidth := 0
	for _, res := range r.Results {
		targetWidth = max(targetWidth, len([]rune(label(res.Spec))))
	}
	targetWidth = min(targetWidth, 48)

	for _, res := range r.Results {
		fmt.Fprintf(&b, "%-5s  %-10s  %-*s  %6s  %s\n",
			statusLabel(res.Status), res.Spec.Kind, targetWidth, clip(label(res.Spec), 48),
			fmt.Sprintf("%dms", res.LatencyMS), res.Detail)
		if verbose {
			writeDetails(&b, res)
		}
	}

	ok, warn, failed := r.Counts()
	fmt.Fprintf(&b, "\nResumo: %d ok, %d aviso(s), %d falha(s)\n", ok, warn, failed)

	_, err := io.WriteString(w, b.String())
	return err
}

func label(s Spec) string {
	if s.Name != "" {
		return s.Name + " (" + s.Target + ")"
	}
	return s.Target
}

func clip(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

func writeDetails(b *strings.Builder, res Result) {
	const indent = "       "
	if len(res.Redirects) > 0 {
		fmt.Fprintf(b, "%sredirecionamentos: %s → %s\n", indent, res.Spec.Target, strings.Join(res.Redirects, " → "))
	}
	c := res.Cert
	if c == nil {
		return
	}
	if len(c.Names) > 0 {
		fmt.Fprintf(b, "%snomes do certificado: %s\n", indent, strings.Join(c.Names, ", "))
	}
	fmt.Fprintf(b, "%scadeia enviada pelo servidor (%d):\n", indent, len(c.Chain))
	for i, cc := range c.Chain {
		mark := ""
		if cc.SelfSigned {
			mark = "  [autoassinado]"
		}
		if cc.DaysLeft < 0 {
			mark += "  [VENCIDO]"
		}
		fmt.Fprintf(b, "%s  %d  %s  ← emitido por %s  · vence %s (%d dias)%s\n",
			indent, i, cc.Subject, cc.Issuer, cc.NotAfter.Format("2006-01-02"), cc.DaysLeft, mark)
	}
	if c.FetchedIntermediate != "" {
		fmt.Fprintf(b, "%s  —  %s  ← FALTANDO no servidor (baixado pelo AIA só para o diagnóstico)\n", indent, c.FetchedIntermediate)
	}
}
