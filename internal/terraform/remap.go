package terraform

import (
	"context"
	"fmt"
	"strings"
)

// RemapCategory classifica cada recurso do state diante de uma troca de
// assinatura.
//
// São três e não duas de propósito: o terceiro grupo é o perigoso, e some se
// for tratado como "não se aplica".
type RemapCategory string

const (
	// RemapTarget: o ID tem a assinatura de origem no caminho e pode ser
	// reescrito. É o caso que o comando resolve.
	RemapTarget RemapCategory = "remap"

	// RemapUntouched: o ID não menciona a assinatura de origem. ID de storage
	// container é URL, ID de recurso filho às vezes é só o nome — nenhum deles
	// precisa mudar quando a assinatura muda.
	RemapUntouched RemapCategory = "untouched"

	// RemapOpaque: a assinatura de origem aparece no ID, mas não como segmento
	// de caminho — base64, querystring, formato do provedor. Reescrever às
	// cegas produziria um ID inválido, e ignorar deixaria a migração pela
	// metade em silêncio. Então para e pede atenção.
	RemapOpaque RemapCategory = "opaque"
)

// RemapEntry é um recurso do state diante da troca.
type RemapEntry struct {
	Address  string        `json:"address"`
	Mode     string        `json:"mode"`
	Category RemapCategory `json:"category"`

	// CurrentID e NewID só são preenchidos na categoria remap.
	CurrentID string `json:"current_id,omitempty"`
	NewID     string `json:"new_id,omitempty"`

	// Reason explica a categoria quando ela não é remap.
	Reason string `json:"reason,omitempty"`
}

// RemapRequest descreve a troca pretendida.
type RemapRequest struct {
	From string
	To   string

	// ResourceGroup estreita a troca a um resource group. Um move costuma ser
	// de um RG inteiro, e sem esse filtro a troca atingiria recursos da mesma
	// assinatura que não foram movidos — apontando o state para IDs que não
	// existem.
	ResourceGroup string

	Account   string
	Container string
	Key       string

	ContainerURL string

	// Module é o retrato do diretório de trabalho, quando houver. Sem ele as
	// verificações de configuração não acontecem, e o --apply é recusado antes
	// de qualquer coisa.
	Module *ModuleSnapshot
}

// RemapPlan é o que aconteceria, antes de acontecer.
type RemapPlan struct {
	From string `json:"from"`
	To   string `json:"to"`

	ResourceGroup string `json:"resource_group,omitempty"`
	Container     string `json:"container"`
	Key           string `json:"key"`
	Environment   string `json:"environment,omitempty"`
	ModuleDir     string `json:"module_dir,omitempty"`

	Checks  []Check      `json:"checks"`
	Entries []RemapEntry `json:"entries"`
}

// Blocked informa se alguma verificação reprovou.
func (p *RemapPlan) Blocked() bool {
	for _, c := range p.Checks {
		if c.Status == CheckFail {
			return true
		}
	}
	return false
}

// Targets são os recursos que serão remapeados.
func (p *RemapPlan) Targets() []RemapEntry { return p.byCategory(RemapTarget) }

// Opaque são os que mencionam a assinatura em formato não reescrevível.
func (p *RemapPlan) Opaque() []RemapEntry { return p.byCategory(RemapOpaque) }

// Untouched são os que não mencionam a assinatura de origem.
func (p *RemapPlan) Untouched() []RemapEntry { return p.byCategory(RemapUntouched) }

func (p *RemapPlan) byCategory(c RemapCategory) []RemapEntry {
	var out []RemapEntry
	for _, e := range p.Entries {
		if e.Category == c {
			out = append(out, e)
		}
	}
	return out
}

func (p *RemapPlan) add(name string, status CheckStatus, format string, args ...interface{}) {
	p.Checks = append(p.Checks, Check{
		Name:   name,
		Status: status,
		Detail: fmt.Sprintf(format, args...),
	})
}

// PlanRemap monta o plano de troca de assinatura, sem escrever nada.
func PlanRemap(ctx context.Context, client StateClient, req RemapRequest) (*RemapPlan, error) {
	if err := ValidateRemap(req.From, req.To); err != nil {
		return nil, err
	}

	plan := &RemapPlan{
		From:          req.From,
		To:            req.To,
		ResourceGroup: req.ResourceGroup,
		Container:     req.ContainerURL,
		Key:           req.Key,
		Environment:   environmentOf(req.Key),
		Checks:        []Check{},
		Entries:       []RemapEntry{},
	}

	// O storage account do backend não pode estar na assinatura que está
	// saindo: se estiver, o próprio state desaparece no meio da operação e não
	// sobra nada para corrigir depois. Com a origem inferida, o aviso só pode
	// ser escrito depois de ler o state.
	if req.From != "" {
		checkBackendOutOfScope(plan, req)
	}

	entry, err := findState(ctx, client, req.Key)
	if err != nil {
		return nil, err
	}
	if entry == nil {
		plan.add("state existe", CheckFail,
			"%s não existe no container — confira a chave do backend", req.Key)
		return plan, nil
	}
	plan.add("state existe", CheckOK, "%s, %d bytes", entry.Path, entry.SizeBytes)

	if entry.Locked() {
		plan.add("state destravado", CheckFail, "tem lease ativo; a operação esperaria e estouraria")
	} else {
		plan.add("state destravado", CheckOK, "sem lease ativo")
	}

	inspection, err := InspectStateBlob(ctx, client, req.Key)
	if err != nil {
		return nil, err
	}

	if req.From == "" {
		from, ok := inferFrom(plan, inspection.Resources, req)
		if !ok {
			return plan, nil
		}
		req.From = from
		plan.From = from
		// Fica no topo, como quando a origem vem por flag: é o aviso que mais
		// importa e não pode se perder no meio das verificações.
		checkBackendOutOfScope(plan, req)
		n := len(plan.Checks)
		plan.Checks = append(plan.Checks[n-1:], plan.Checks[:n-1]...)
	}

	plan.Entries = classifyForRemap(inspection.Resources, req)
	checkTargets(plan)
	checkModule(plan, req.Module, inspection.Lineage, req.From)

	return plan, nil
}

// ValidateRemap recusa o par de assinaturas antes de qualquer I/O.
func ValidateRemap(from, to string) error {
	if to == "" {
		return fmt.Errorf("informe a assinatura de destino (--to); a de origem (--from) sai do state quando omitida")
	}
	if from != "" && strings.EqualFold(from, to) {
		return fmt.Errorf("origem e destino são a mesma assinatura: %s", from)
	}
	return nil
}

// inferFrom descobre a assinatura de origem pelos ids do próprio state.
//
// Só aceita resposta única. A de destino não conta, porque um state remapeado
// pela metade já tem ids nela; data source não conta, porque não é remapeado.
// Com mais de uma candidata, escolher seria adivinhar qual foi movida — então
// lista as candidatas e pede o --from.
func inferFrom(plan *RemapPlan, resources []StateResource, req RemapRequest) (string, bool) {
	vistas := map[string]bool{}
	var candidatas []string

	for _, r := range resources {
		if r.Mode == "data" {
			continue
		}
		if req.ResourceGroup != "" && !containsFold(r.ID, "/resourceGroups/"+req.ResourceGroup) {
			continue
		}
		sub := subscriptionOf(r.ID)
		if sub == "" || strings.EqualFold(sub, req.To) {
			continue
		}
		chave := strings.ToLower(sub)
		if !vistas[chave] {
			vistas[chave] = true
			candidatas = append(candidatas, sub)
		}
	}

	escopo := "no state"
	if req.ResourceGroup != "" {
		escopo = "nos ids do resource group " + req.ResourceGroup
	}

	switch len(candidatas) {
	case 1:
		plan.add("assinatura de origem", CheckOK, "inferida do state: %s", candidatas[0])
		return candidatas[0], true
	case 0:
		plan.add("assinatura de origem", CheckFail,
			"nenhuma assinatura além do destino aparece %s — o state já foi remapeado, ou confira o --to", escopo)
	default:
		plan.add("assinatura de origem", CheckFail,
			"%d assinaturas aparecem %s (%s) — informe qual foi movida com --from, ou estreite com --rg",
			len(candidatas), escopo, strings.Join(candidatas, ", "))
	}
	return "", false
}

// subscriptionOf extrai a assinatura de um id ARM, ou vazio se não for um.
func subscriptionOf(id string) string {
	const marca = "/subscriptions/"
	i := strings.Index(strings.ToLower(id), marca)
	if i < 0 {
		return ""
	}
	resto := id[i+len(marca):]
	if j := strings.Index(resto, "/"); j >= 0 {
		resto = resto[:j]
	}
	return resto
}

// checkBackendOutOfScope é a verificação que não pode faltar.
//
// O heimdall não tem como saber em qual assinatura o storage account do backend
// mora — isso é control plane, e quem roda o comando pode ter só acesso de
// dados. Então em vez de afirmar, avisa: quem conhece o ambiente confirma.
func checkBackendOutOfScope(plan *RemapPlan, req RemapRequest) {
	plan.add("backend fora do escopo", CheckWarn,
		"confirme que o storage account %s NÃO está na assinatura %s. "+
			"Se estiver, o state desaparece no meio da operação e não há como corrigir depois",
		req.Account, req.From)
}

// classifyForRemap separa os recursos nas três categorias.
func classifyForRemap(resources []StateResource, req RemapRequest) []RemapEntry {
	prefixo := "/subscriptions/" + req.From
	entries := make([]RemapEntry, 0, len(resources))

	for _, r := range resources {
		entry := RemapEntry{Address: r.Address, Mode: r.Mode, CurrentID: r.ID}

		switch {
		// Data source relê a cada plan e se corrige sozinho; e não se importa
		// data source de qualquer forma.
		case r.Mode == "data":
			entry.Category = RemapUntouched
			entry.Reason = "data source: relido a cada plan, se corrige sozinho"

		case r.ID == "":
			entry.Category = RemapUntouched
			entry.Reason = "sem id no state"

		case containsFold(r.ID, prefixo):
			if req.ResourceGroup != "" && !containsFold(r.ID, "/resourceGroups/"+req.ResourceGroup) {
				entry.Category = RemapUntouched
				entry.Reason = "fora do resource group " + req.ResourceGroup
				break
			}
			entry.Category = RemapTarget
			entry.NewID = replaceFold(r.ID, req.From, req.To)

		// A assinatura aparece, mas não como segmento de caminho. É o caso do
		// id em base64 que apareceu num state real: reescrever às cegas daria
		// um id inválido.
		case containsFold(r.ID, req.From):
			entry.Category = RemapOpaque
			entry.Reason = "a assinatura aparece no id, mas não como caminho — formato do provedor"

		default:
			entry.Category = RemapUntouched
			entry.Reason = "o id não menciona a assinatura de origem"
		}

		entries = append(entries, entry)
	}

	return entries
}

func checkTargets(plan *RemapPlan) {
	alvos := len(plan.Targets())
	opacos := len(plan.Opaque())

	if alvos == 0 {
		plan.add("recursos a remapear", CheckFail,
			"nenhum recurso do state tem a assinatura de origem no id — confira o --from")
	} else {
		plan.add("recursos a remapear", CheckOK, "%d de %d", alvos, len(plan.Entries))
	}

	if opacos > 0 {
		plan.add("ids não reescrevíveis", CheckFail,
			"%d recurso(s) mencionam a assinatura em formato que este comando não reescreve; "+
				"corrija-os antes, senão a migração fica pela metade", opacos)
	}
}

func containsFold(s, sub string) bool {
	return strings.Contains(strings.ToLower(s), strings.ToLower(sub))
}

func replaceFold(s, old, new string) string {
	i := strings.Index(strings.ToLower(s), strings.ToLower(old))
	if i < 0 {
		return s
	}
	return s[:i] + new + replaceFold(s[i+len(old):], old, new)
}
