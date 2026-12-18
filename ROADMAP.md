# Roadmap

Cada item diz **por que** está aqui. Os que vieram de achado real em ambiente de
verdade estão marcados como tal — esses têm prioridade sobre os que vieram de
ideia.

## Entregue

| Comando | Verificado contra |
| --- | --- |
| `terraform plan-review` | fixtures reais de `terraform show -json` |
| `terraform states list` / `show` | container real, 57 states |
| `terraform states rm` / `mv` | state real (preflight); backend local (`--apply`) |
| `terraform import` | state real (preflight); backend local (`--apply`) |
| `terraform states coverage` | assinatura real (16 RGs) cruzada com container real (61 states) |
| `terraform states remap` | move real: 3 ids novos conferidos no Azure (plano); runner falso (`--apply`) |
| `pipeline diagnose` | corpus de 12 falhas reais (11 de Terraform, 1 de IIS) |
| `pipeline diagnose --run` / `--url` e template de passo `failed()` | execução real (2026-11-27): task certa achada, carimbo de tempo e CRLF conferidos. Backend vindo de task irmã e o template ainda **só com API simulada** |
| `pipeline variables` | organização real, 63 grupos e 398 variáveis |
| `pipeline connections` | organização real, 61 service connections |
| `pipeline references` | organização real: 61 conexões e 67 Variable Groups varridos |
| `net check` | DNS, TCP, TLS, HTTP contra alvos públicos reais; SQL Server contra o gateway do Azure SQL; demais bancos e filas **só servidor simulado** |
| `--app`/`--env` com `key_pattern` e `remap` inferindo o `--from` | **só teste unitário** (2026-12-18); o primeiro move real fecha a verificação junto com o `remap --apply` |
| perfis de configuração | `--profile` verificado contra o container e a organização reais |
| `heimdall version` e tags `v0.1.0` a `v0.4.0` | `go install …@v0.2.0` instala por versão, sem clonar |

## Usar antes de construir

Coisas que as ferramentas já encontraram e que dependem de decisão, não de
código. Valem mais do que qualquer item abaixo.

- **21 variáveis com nome de segredo sem marcação de secreta**, em 13 grupos —
  entre elas PATs do Docker, connection string de Cosmos DB e chaves privadas.
  Marcar como secreta é ação de portal; o `variables show` diz quais são.
- **3 states com `key=` no caminho** (`key=dev/gvpay.tfstate` e companhia). São
  states órfãos com recurso dentro. O caminho é `states show` para ver o que
  têm, depois `import` ou `state mv` para o state certo.
- **7 states suspeitos de estarem vazios**, confirmáveis um a um com
  `states show`. O `prod/redis.tfstate` já foi confirmado vazio.
- **1 state com `$(AliasAssinaturaParaTFState)` no nome** — variável da pipeline
  que não resolveu.
- **51 das 61 service connections dependem de client secret** (`ServicePrincipal`),
  e só uma usa federação de identidade de carga de trabalho. Cada migração para
  federação elimina uma renovação futura e um motivo de pipeline quebrada.

## Próximo

### Rodar o `diagnose --url` e o template contra a API real
**Dívida de verificação, a mais barata da lista.** O formato de build, timeline
e log (texto com carimbo de tempo e BOM) veio da referência da API 7.1, e os
testes usam respostas montadas a partir dela. O roteiro está no TESTING.md, e
a pergunta que mais importa é a quarta: o log da task que falhou já está
disponível enquanto o job ainda roda? O template depende disso. Se não
estiver, o template passa a rodar num job separado com `dependsOn` e
`condition: failed()`.

### `states coverage` em vários containers de uma vez
**Achado real, 2026-10-13, e o mais forte da lista: a falta disso já produziu
uma conclusão errada.** O `coverage` do container `nap` apontou 11 resource
groups "sem state". Varrendo os outros 7 containers da mesma conta à mão, 5
deles (`fichascompl-dev-rg`, `fichascomplcomp-dev`/`hml`, `fichascomplfront-dev`/`hml`)
têm state em `area87`. A ressalva impressa salvou a leitura, mas depender de
quem lê fazer um laço de shell é o que precisa acabar.

Desenho: `--container` aceitando vários, ou `--all-containers` listando os
containers da conta. A listagem de containers é plano de dados do Storage, a
mesma permissão que o comando já pede. Cada container continua sendo varrido
como hoje; o que muda é o relatório dizer EM QUAL container está o state.

Efeito colateral útil, do mesmo laço à mão: o container `servicosbase` tem 5
states rastreando resource groups que não estão mais na assinatura
(`certificados-dev-rg`, `gvcollegepro-dev`/`hml-rg`, `gvhuborquestrador-dev`/`hml-rg`).
Dois deles batem com os Variable Groups que o `references` achou.

### Rodar o `remap --apply` contra um move de verdade
**Dívida de verificação, não de código.** O plano já foi conferido contra um
move real (`webappdesenvolvimento-dev-rg`, de `92dbecc2` para `51852c54`, com os
três ids novos existindo no destino). Falta a execução, que precisa do
repositório do módulo clonado e com `terraform init` feito. Enquanto não rodar,
o `--apply` tem só teste com runner falso — e está escrito assim no README.

### Validade real das credenciais, via Microsoft Graph
**A premissa original estava errada.** O roadmap dizia que "a API do Azure
DevOps sabe a validade de verdade". Não sabe: o objeto `ServiceEndpoint` não
tem campo nenhum de expiração — só `authorization.scheme`, `isReady`,
`operationStatus`, tipo e dono. Verificado na referência da API antes de
construir.

O que foi entregue no lugar (`pipeline connections list`) responde a pergunta
anterior: **quais conexões dependem de algo que vence**. Na organização real,
51 de 61 usam `ServicePrincipal`, e só uma usa federação de identidade.

Para a data em si seria preciso o Microsoft Graph: dado o `serviceprincipalid`
da conexão, ler `passwordCredentials[].endDateTime` da app registration. Fica
como item futuro com uma ressalva séria: isso exige permissão de tenant
(`Application.Read.All`), que boa parte dos usuários não tem — e um comando que
só funciona para administrador vale menos que o que já existe.

### Duplicatas e erros de digitação em service connection
**Veio de achado real.** Na listagem de 61 conexões aparecem pares que apontam
para a mesma assinatura e diferem só por grafia:

- `ACR MPN-EDAPPER-NAP(...)` e `ACR-MPN-EDAPPER-NAP(...)`
- `DeviosACR - MPN - IBARTMANN - SB (...)` e `DevopsACR - MPN - IBARTMANN - SB (...)`
  — o primeiro é "Devios", erro de digitação de "Devops"
- `MPN - AMACIEL - (...)` e `MPN - AMACIEL - NAP (...)`

Mesma ideia da detecção de irregularidade nos states: agrupar por GUID de
assinatura no nome e apontar os candidatos a duplicata. Barato, e cada par
desses é uma conexão a menos para renovar quando o segredo vencer.

## Propostas de 2026-11-27: o heimdall como ferramenta de todo dia

Nenhuma destas veio de achado real ainda. Vieram de olhar onde está o atrito
de uso: na maioria das vezes, o trabalho entre ter o problema e conseguir rodar
o heimdall é maior que o trabalho do próprio heimdall. A ordem é a de
prioridade, e a regra do projeto continua valendo: assinatura nova só com log
real.

### Gerar blocos `import {}` a partir do `coverage`
Hoje o `coverage` diz quais resource groups não têm state, e para aí. O passo
seguinte é listar os recursos de cada RG pelo ARM e escrever um arquivo de
blocos `import` (Terraform 1.5+), para usar com
`terraform plan -generate-config-out`. Nada é aplicado e o state não é
editado: o plano mostra tudo antes, como os princípios pedem. Os 11 RGs sem
state do achado de 2026-10-13 viram fila de trabalho em vez de relatório.
Depende do `coverage` em vários containers, senão a fila nasce com RG que tem
state em outro lugar.

### `heimdall check`: quem sou eu e o que consigo ler
Diz quem está logado, em qual tenant, e testa leitura no Storage (data plane),
no ARM (`Reader`) e no Azure DevOps. A confusão de 403 no Storage com acesso de
portal, e a do HTTP 203 com página de login, já apareceram e estão explicadas
em mensagem de erro. Um comando que testa tudo de uma vez evita descobri-las
uma por comando.

### Binários prontos por release
Instalar hoje exige Go 1.25 na máquina, o que barra boa parte de quem usaria.
goreleaser no workflow de tag, publicando para Linux, Windows e macOS. O
template de pipeline também ganharia: baixar um binário é mais rápido e
depende de menos coisa que `GoTool` + `go install`.

### `pipeline failures`: o que mais quebra
`--definition X --since 7d`: lista as execuções que falharam e agrupa por
assinatura, reaproveitando o `DiagnoseRun`. Responde "qual erro mais se
repete" e, com um `--save-unmatched` gravando em `logs-raw/` os logs que
nenhuma assinatura reconheceu, aumenta o corpus de 11 casos do jeito que a
regra do projeto pede: com log real por trás. É o caminho mais provável para
destravar a assinatura de state lock preso.

### `pipeline preview`: o YAML como ele vai rodar
A API `_apis/pipelines/{id}/preview` devolve o YAML final, com templates
expandidos e parâmetros resolvidos. Pode ser a definição que falta ao
`pipeline templates` (em "Depois"): erro de template hoje só aparece na hora de
enfileirar. Somente leitura.

### `plan-review -o markdown` e comentário no PR
O gate já existe. Faltam o markdown, reaproveitando o padrão do
`diagnose -o markdown`, e, depois, publicar no PR do Azure Repos. Publicar é
escrita, então precisa de `--apply` ou similar.

### Checar o backend antes de rodar
Validar o `-backend-config` do YAML e dos tfvars contra a convenção de nomes.
Os 3 states com `key=` no caminho e o `$(AliasAssinaturaParaTFState)` não
resolvido foram achados pelo `states list` depois do estrago. Pegos antes, nem
teriam virado state.

### Blocos `moved` em vez de `states mv`
Quando a mudança é refatoração de módulo, gerar o bloco `moved` deixa a
mudança revisável em PR e roda no apply normal. O CLAUDE.MD já aceita `moved`
como caminho.

### Perfil sem digitar
Deduzir org e projeto do `git remote` (`dev.azure.com/org/projeto`), e um
`heimdall profile init` que descobre os containers da conta e escreve o
`.heimdall.yaml`. O `--run 123` sozinho, dentro do repositório, passaria a
bastar.

### `heimdall mcp`
Expor os comandos de leitura como ferramentas para um assistente de IA. A
lógica de domínio já é pura, então o trabalho é parecido com o do
`heimdall-server`, com demanda mais próxima. Só leitura; nenhum `--apply` por
esse caminho.

### O que fica de fora
Virar invólucro de `az` ou `terraform`, ou refazer tflint e checkov. O valor do
heimdall está nas perguntas que essas ferramentas não respondem.

## Propostas de 2026-12-18: o move entre assinaturas no dia a dia

**Veio de uso real**: mover recursos de assinatura é rotina, e o state é
corrigido à mão depois. O `remap` já fazia a correção. Esta leva tira a
digitação: `--app`/`--env` montam a chave pelo `key_pattern` e o `--from` sai
do state, então basta `--profile nap --env dev --app X --to <guid>`. O que
segue é o resto, em ordem de prioridade.

### Rodar o remap no próximo move real
Antes de qualquer item abaixo. Fecha a lacuna do `--apply` e verifica o
`--app`/`--env` e a inferência do `--from` contra um state de verdade. O que
doer nessa execução reordena esta lista.

### Lista do que conferir depois do move
O state certo não basta: o plan ainda quebra se o resto continuar apontando
para a assinatura antiga. Um relatório que junta o que o heimdall já lê:

- `ARM_SUBSCRIPTION_ID` e afins nos Variable Groups (`pipeline variables`);
- a service connection que a pipeline usa, ainda na assinatura antiga
  (`pipeline references` já faz esse cruzamento);
- ids fixos com `/subscriptions/<antiga>` nos `.tf` e `.tfvars` do `--chdir`;
- o backend, se o storage account foi junto (o `remap` já avisa);
- **role assignments, que não acompanham o move**: o escopo muda e elas se
  perdem.

É só leitura e reaproveita comandos prontos, por isso vem primeiro.

### `--to` descoberto pelo Azure Resource Graph
Dado o RG que o state rastreia, achar em qual assinatura ele está agora, entre
as que o usuário enxerga. O comando ficaria só com `--app` e `--env`.
**Ressalva do CLAUDE.MD**: o `remap` não consulta o ARM porque, para quem tem
só acesso de dados, um 403 é indistinguível de "não existe". Então a busca é
opcional: sem permissão vira erro explícito pedindo o `--to`, nunca "não
encontrado".

### `states find`: quais states um move atinge
`--rg X` ou `--subscription Y`, varrendo um ou vários containers, lista os
states com id apontando para lá. Um RG movido costuma afetar mais de um state
(a API, a infra compartilhada, o front). O `coverage` já detecta "state
rastreia RG que não está na assinatura"; com o Resource Graph, poderia dizer
"movido para Y, rode o remap". Depende do `coverage` em vários containers.

### Remap de vários states de uma vez
Com o `find`, aplicar o `remap` a todos os states atingidos em sequência,
parando no primeiro que reprovar. Cada um continua precisando do próprio
`--chdir`, o que limita: talvez o caminho seja o template de pipeline abaixo.

### Template de pipeline para o remap
`heimdall-remap.yml` com parâmetros `app`, `env` e `to`: dry-run numa etapa,
aprovação manual, `--apply` na seguinte, com a service connection do time. Tira
da máquina de quem opera o requisito de módulo clonado com `init` feito — e o
heimdall continua não rodando `init`: o passo de init é do YAML.

### Estudar `import {}` + `removed {}` em vez de `rm` + `import`
Deixaria a correção revisável no PR e aplicada no apply normal. **Não está
verificado** como o Terraform trata um bloco `import` para endereço que já
está no state com outro id; precisa de teste com terraform de verdade antes de
qualquer desenho. O `moved {}` não serve: muda endereço, não id.

## Depois

### O move em si, entre assinaturas
O `states remap` já entregou a parte do state: dado que o move aconteceu (hoje
pelo portal de FinOps), ele troca a assinatura nos ids. Falta o move em si — o
`validateMoveResources` do Azure como primeiro passo, e acompanhar a operação
assíncrona até o fim. Só vale construir se o portal de FinOps deixar de ser o
lugar onde o move acontece.

Uma parte vale mesmo com o move no portal: um `move plan` só de leitura, antes
do move, com o resultado do `validateMoveResources` (o que pode ser movido) e
os states, Variable Groups e service connections que serão afetados. É a lista
de pós-move, só que antes.

**O que está pendente de verificação, e é mais urgente que construir:** o
`remap --apply`. O plano já foi conferido contra um move real — o
`webappdesenvolvimento-dev-rg`, que saiu da assinatura `92dbecc2` e está na
`51852c54`, com os três ids novos existindo lá. Falta rodar a execução a partir
do diretório do módulo.

### Assinatura de state lock preso
**Bloqueada por falta de dado.** Não há nenhum caso no corpus de 11 falhas. Sem
log real, a mensagem e a extração seriam chute — e é regra do projeto que
assinatura só entra com amostra por trás.

### `pipeline templates`
Está no escopo do `CLAUDE.MD` e nada existe. Precisa de definição antes de
desenho: qual é a dor concreta com os templates compartilhados hoje?

### `heimdall doctor`
Um comando que junta o que os outros fazem: recebe um log de pipeline, roda o
`diagnose` e, para os achados que viram `terraform import`, já executa o
preflight contra o state. Hoje o `diagnose` monta o comando mas não sabe contra
qual backend rodá-lo.

Agora que os perfis existem, ele tem como saber qual backend é qual: bastaria
um `--profile` no diagnose. Com o `diagnose --run`, o log nem precisa ser
baixado: o `doctor` recebe o link da execução e o backend já vem do log do
init.

### `cmd/heimdall-server`
O portal HTTP previsto na arquitetura. A lógica de domínio já está em funções
puras sem I/O justamente para isso, mas não há demanda concreta ainda.

## Lacunas conhecidas

Não são planos, são coisas que a documentação afirma e que ainda não foram
provadas:

- Nenhum `--apply` (`import`, `state rm`, `state mv`) rodou contra um backend
  azurerm real. O caminho tem teste de integração com terraform de verdade, mas
  em backend local. Fecha sozinha na primeira operação legítima em dev.
- A leitura da metadata `terraformlockid` só tem teste unitário: o lease usado
  na verificação foi criado por fora do Terraform, então não havia metadata.
  Fecha sozinha no primeiro lock preso de verdade.
- O exemplo do README com `diagnose --log` como passo `failed()` imprime o
  relatório no stdout do passo. O agente executa `##vso[` que apareça ali, e a
  evidência é texto de log alheio. O template novo grava em arquivo; o exemplo
  antigo deveria fazer o mesmo, ou o texto deveria neutralizar `##vso[`.
- As checagens de Postgres, MySQL, Redis, RabbitMQ e Service Bus do
  `net check` só falaram com servidor simulado, montado a partir da
  especificação de cada protocolo. A de SQL Server já respondeu contra o
  gateway do Azure SQL (2026-11-27: versão e "criptografia obrigatória"
  lidas); falta uma instância on-premises.
- O workflow de CI nunca rodou. A sintaxe do YAML não foi validada localmente,
  só os comandos que ele executa.

## Usar antes de construir — achado do `pipeline references`

**Achado real, 2026-10-13.** Nove Variable Groups do projeto NAP apontam para
uma service connection chamada `MPN - RGRIEBLER - NAP (92dbecc2-...)`, e
nenhuma das 61 service connections do projeto aponta para essa assinatura. Os
grupos: GVhub-Orquestrador dev e prod, GVmodeloExemplo-Frontend-app-dev,
GVPushweb-Api-dev, GVtopicManager-Api-dev, TelemetriaGVcollege-Api dev e hml,
TestProject-Api-dev e WebAppDesenvolvimento-Api-dev.

Não dá para dizer pelo heimdall por que a conexão não está lá — outro projeto,
apagada, ou fora desta listagem. É decisão, não código: ou a conexão volta, ou
os nove grupos passam a apontar para outra. Vale mais que qualquer item abaixo.

## Escrita em library, se um dia fizer sentido
A API de atualização é `PUT` que substitui o mapa de variáveis, e a leitura
devolve `null` nas secretas — GET + PUT apagaria segredo. O caminho viável é o
`az pipelines variable-group variable update`, que altera só a variável
indicada e preserva as secretas (achado do Lucas, de script dele em produção).
Só vale construir se trocar valor em muitos grupos virar rotina; hoje o
`references` aponta e a alteração é manual, de propósito.

## Usar antes de construir — achado do `states coverage`

**Achado real, 2026-10-13.** Na assinatura `92dbecc2` (MPN - RGRIEBLER), dos 16
resource groups, **5 têm state** no container `nap` e **11 não têm**. Os sem
state, com o responsável que a tag declara:

| Resource group | Responsável (tag) |
| --- | --- |
| ACR-RGRIEBLER-rg | epravtz@gvdasa.com.br |
| fichascompl-dev-rg | aubatuba@gvdasa.com.br |
| fichascomplcomp-dev-rg / -hml-rg | lvargas@gvdasa.com.br |
| fichascomplfront-dev-rg / -hml-rg | lvargas@gvdasa.com.br |
| filtroservicebus-dev-rg | aubatuba@gvdasa.com.br |
| gvlog-dev-rg | aubatuba@gvdasa.com.br |
| painelfront-hml-rg | tbauer@gvdasa.com.br |
| rg-gvCert | Marcelo Dalpiaz |
| terraform | cfrancisco@gvdasa.com.br |

Antes de ler como "11 feitos à mão": o comando só enxerga o container `nap` da
conta `gvdasaterraformstate`. Se algum desses tem state em outro backend, não é
feito à mão — é invisível para esta varredura. **A decisão é confirmar isso
antes de agir**, e aí o que sobrar é a fila de importação.

Dois states rastreiam resource group que não está mais na assinatura:
`dev/testprojectapi.tfstate` e `dev/webappdesenvolvimentoapi.tfstate`. O segundo
é o move já conhecido; o primeiro é o mesmo caso ou um RG apagado.
