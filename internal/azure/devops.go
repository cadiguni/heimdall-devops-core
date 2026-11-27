package azure

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
)

// devOpsResourceID é o application ID do Azure DevOps no Entra ID. O token
// precisa ser pedido para este GUID, não para uma URI de recurso — a própria
// documentação da Microsoft insiste nesse ponto.
//
// Confirmado em learn.microsoft.com/azure/devops/cli/entra-tokens.
const devOpsResourceID = "499b84ac-1321-427f-aa17-267ca6975798"

// devOpsAPIVersion é a versão da API REST usada nas chamadas.
const devOpsAPIVersion = "7.1"

// VariableValue é uma variável dentro de um Variable Group.
//
// Value é ponteiro de propósito: a API devolve null no valor das variáveis
// secretas, e "null" precisa ser distinguível de "string vazia".
type VariableValue struct {
	Value      *string `json:"value"`
	IsSecret   bool    `json:"isSecret"`
	IsReadOnly bool    `json:"isReadOnly"`
}

// VariableGroup é um Variable Group do Azure DevOps.
type VariableGroup struct {
	ID          int                      `json:"id"`
	Name        string                   `json:"name"`
	Description string                   `json:"description"`
	Type        string                   `json:"type"`
	IsShared    bool                     `json:"isShared"`
	Variables   map[string]VariableValue `json:"variables"`
	ModifiedOn  time.Time                `json:"modifiedOn"`
	ModifiedBy  IdentityRef              `json:"modifiedBy"`
}

// IdentityRef é a referência a uma identidade do Azure DevOps. Exportada
// porque aparece em VariableGroup, e quem monta um grupo em teste precisa
// conseguir preenchê-la.
type IdentityRef struct {
	DisplayName string `json:"displayName"`
}

// ModifiedByName é quem mexeu por último, ou string vazia.
func (g VariableGroup) ModifiedByName() string {
	return g.ModifiedBy.DisplayName
}

// VariableGroupLister lista os Variable Groups de um projeto.
//
// Como no restante do módulo, a interface existe para o domínio ser exercitado
// sem chamar o serviço de verdade.
type VariableGroupLister interface {
	ListVariableGroups(ctx context.Context) ([]VariableGroup, error)
}

// DevOpsClient fala com a API REST do Azure DevOps de um projeto.
type DevOpsClient struct {
	organization string
	project      string
	baseURL      string

	httpClient *http.Client

	// token devolve o bearer a cada chamada. É função para o teste poder
	// substituir sem precisar de Entra ID.
	token func(ctx context.Context) (string, error)
}

// ProjectURL é o endereço do projeto, para o comando dizer contra o que está
// operando antes de mostrar qualquer coisa.
func (c *DevOpsClient) ProjectURL() string {
	return fmt.Sprintf("%s/%s/%s", c.baseURL, c.organization, c.project)
}

// NewDevOpsClient conecta usando DefaultAzureCredential, a mesma identidade dos
// demais comandos: localmente a sessão do 'az login'.
//
// Dentro de uma pipeline, com SYSTEM_ACCESSTOKEN mapeado, usa o token do job
// (ver pipelineJobToken).
//
// Não existe caminho de PAT aqui de propósito. Um PAT é um segredo de longa
// duração que vazaria em histórico de shell e em log de pipeline, exatamente o
// que a ausência de access key evita no acesso ao Storage.
func NewDevOpsClient(organization, project string) (*DevOpsClient, error) {
	if organization == "" {
		return nil, fmt.Errorf("organização do Azure DevOps não informada")
	}
	if project == "" {
		return nil, fmt.Errorf("projeto do Azure DevOps não informado")
	}

	client := &DevOpsClient{
		organization: organization,
		project:      project,
		baseURL:      "https://dev.azure.com",
		httpClient:   http.DefaultClient,
	}

	if token, ok := pipelineJobToken(os.Getenv); ok {
		client.token = func(context.Context) (string, error) { return token, nil }
		return client, nil
	}

	cred, err := azidentity.NewDefaultAzureCredential(nil)
	if err != nil {
		return nil, fmt.Errorf("não foi possível obter credencial do Entra ID (tente 'az login'): %w", err)
	}
	client.token = tokenFromCredential(cred)
	return client, nil
}

// pipelineJobToken devolve o token do job quando o heimdall roda dentro de uma
// pipeline do Azure DevOps que o expôs.
//
// Não é PAT, e a diferença é o motivo de existir: o System.AccessToken é
// emitido pelo próprio Azure DevOps para um job, vence quando o job acaba,
// é mascarado no log pelo agente, e só chega ao processo por variável de
// ambiente que o YAML precisa mapear explicitamente. Nada disso vale para um
// PAT, que é segredo de longa duração digitado por alguém.
//
// As duas variáveis são exigidas juntas: TF_BUILD é posta pelo agente, então
// um SYSTEM_ACCESSTOKEN esquecido no shell de alguém não troca a identidade
// dos comandos locais em silêncio.
func pipelineJobToken(getenv func(string) string) (string, bool) {
	if !strings.EqualFold(getenv("TF_BUILD"), "true") {
		return "", false
	}
	token := getenv("SYSTEM_ACCESSTOKEN")
	return token, token != ""
}

func tokenFromCredential(cred azcore.TokenCredential) func(context.Context) (string, error) {
	return func(ctx context.Context) (string, error) {
		tk, err := cred.GetToken(ctx, policy.TokenRequestOptions{
			Scopes: []string{devOpsResourceID + "/.default"},
		})
		if err != nil {
			return "", fmt.Errorf("não foi possível obter token para o Azure DevOps: %w", err)
		}
		return tk.Token, nil
	}
}

// ListVariableGroups lista os Variable Groups do projeto.
func (c *DevOpsClient) ListVariableGroups(ctx context.Context) ([]VariableGroup, error) {
	endpoint := fmt.Sprintf("%s/%s/%s/_apis/distributedtask/variablegroups?api-version=%s",
		c.baseURL, url.PathEscape(c.organization), url.PathEscape(c.project), devOpsAPIVersion)

	var payload struct {
		Count int             `json:"count"`
		Value []VariableGroup `json:"value"`
	}
	if err := c.getJSON(ctx, endpoint, &payload); err != nil {
		return nil, err
	}

	return payload.Value, nil
}

func (c *DevOpsClient) getJSON(ctx context.Context, endpoint string, out interface{}) error {
	resp, err := c.get(ctx, endpoint, "application/json", "")
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	return decodeJSON(resp.Body, out, c.ProjectURL())
}

func decodeJSON(r io.Reader, out interface{}, projectURL string) error {
	if err := json.NewDecoder(r).Decode(out); err != nil {
		return fmt.Errorf("resposta inesperada de %s: %w", projectURL, err)
	}
	return nil
}

// get faz a requisição autenticada e devolve a resposta já com o status
// conferido. Quem chama fecha o corpo.
//
// notFound é a mensagem para o 404 quando o recurso pedido é mais específico
// que o projeto: um build inexistente não pode virar "projeto não encontrado".
// Vazio usa a mensagem genérica.
func (c *DevOpsClient) get(ctx context.Context, endpoint, accept, notFound string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("montando requisição: %w", err)
	}

	token, err := c.token(ctx)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", accept)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("chamando %s: %w", c.ProjectURL(), err)
	}

	if resp.StatusCode == http.StatusNotFound && notFound != "" {
		resp.Body.Close()
		return nil, fmt.Errorf("%s", notFound)
	}
	if err := checkDevOpsStatus(resp, c.ProjectURL()); err != nil {
		resp.Body.Close()
		return nil, err
	}
	return resp, nil
}

// checkDevOpsStatus traduz os status que têm causa conhecida.
//
// O 203 é o caso traiçoeiro: quando o token não tem o escopo certo, o Azure
// DevOps devolve a página de login com status 203 em vez de 401, e o corpo
// decodifica em silêncio para uma lista vazia. Sem esta checagem, "token sem
// escopo" apareceria como "nenhum Variable Group".
func checkDevOpsStatus(resp *http.Response, projectURL string) error {
	switch resp.StatusCode {
	case http.StatusOK:
		return nil
	case http.StatusNonAuthoritativeInfo:
		return fmt.Errorf("o Azure DevOps devolveu a página de login para %s: "+
			"o token não é aceito por esta organização.\n"+
			"Confira se a assinatura do 'az login' está no tenant ligado à organização", projectURL)
	case http.StatusUnauthorized, http.StatusForbidden:
		return fmt.Errorf("sem permissão em %s (HTTP %d): "+
			"sua conta precisa de acesso de leitura ao recurso pedido no projeto",
			projectURL, resp.StatusCode)
	case http.StatusNotFound:
		return fmt.Errorf("organização ou projeto não encontrado: %s", projectURL)
	default:
		return fmt.Errorf("resposta inesperada de %s: HTTP %d", projectURL, resp.StatusCode)
	}
}

// ServiceEndpoint é uma service connection do Azure DevOps.
//
// Não há campo de validade aqui, e isso não é omissão: a API não expõe
// nenhum. O que expira é o segredo por trás da conexão, que vive no Entra ID
// (app registration) ou no provedor externo — nunca no Azure DevOps.
type ServiceEndpoint struct {
	ID            string                `json:"id"`
	Name          string                `json:"name"`
	Type          string                `json:"type"`
	Description   string                `json:"description"`
	URL           string                `json:"url"`
	IsShared      bool                  `json:"isShared"`
	IsReady       bool                  `json:"isReady"`
	Owner         string                `json:"owner"`
	CreatedBy     IdentityRef           `json:"createdBy"`
	Authorization EndpointAuthorization `json:"authorization"`
	Data          EndpointData          `json:"data"`
}

// EndpointData é o campo data da conexão, reduzido ao que identifica a
// assinatura.
//
// O critério é o mesmo do Authorization, aplicado ao contrário: ali nada é
// lido porque tudo é credencial; aqui duas coisas são lidas porque não são.
// Declarar só esses dois campos faz o encoding/json descartar o resto do data,
// então a redução é estrutural e não depende de disciplina depois.
type EndpointData struct {
	SubscriptionID   string `json:"subscriptionId"`
	SubscriptionName string `json:"subscriptionName"`
}

// EndpointAuthorization descreve como a conexão se autentica.
//
// Parameters não é lido: o campo carrega material de credencial, e mesmo com o
// serviço mascarando os segredos, copiar o mapa inteiro para dentro do
// programa contraria a regra de nunca manusear o que não é preciso.
type EndpointAuthorization struct {
	Scheme string `json:"scheme"`
}

// ServiceEndpointLister lista as service connections de um projeto.
type ServiceEndpointLister interface {
	ListServiceEndpoints(ctx context.Context) ([]ServiceEndpoint, error)
}

// ListServiceEndpoints lista as service connections do projeto.
func (c *DevOpsClient) ListServiceEndpoints(ctx context.Context) ([]ServiceEndpoint, error) {
	endpoint := fmt.Sprintf("%s/%s/%s/_apis/serviceendpoint/endpoints?api-version=%s",
		c.baseURL, url.PathEscape(c.organization), url.PathEscape(c.project), devOpsAPIVersion)

	var payload struct {
		Count int               `json:"count"`
		Value []ServiceEndpoint `json:"value"`
	}
	if err := c.getJSON(ctx, endpoint, &payload); err != nil {
		return nil, err
	}

	return payload.Value, nil
}
