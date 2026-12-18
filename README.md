# heimdall-devops-core

[![CI](https://github.com/cadiguni/heimdall-devops-core/actions/workflows/ci.yml/badge.svg)](https://github.com/cadiguni/heimdall-devops-core/actions/workflows/ci.yml)

CLI interna em Go para diagnóstico e correção de problemas de DevOps:
Terraform, pipelines Azure DevOps, recursos Azure e conectividade de ambientes.

O foco é o ciclo de investigação real: a pipeline quebrou, o log não diz o
suficiente, e você precisa olhar o plano ou o state antes de agir. Os comandos
são de leitura por padrão e explicitam contra o que estão operando.

## Requisitos

- Go 1.25 ou superior (exigido pelo Azure SDK e pelo terraform-exec)
- `terraform` — só para gerar a entrada do `plan-review`
- Azure CLI (`az`) autenticado — só para os comandos que leem o Azure.
  O `states coverage` precisa também de leitura na assinatura (`Reader`), que é
  permissão separada do acesso ao Storage

## Instalação

Para **usar**, instale por versão — não precisa clonar:

```sh
go install github.com/cadiguni/heimdall-devops-core/cmd/heimdall@v0.4.0
```

Para **desenvolver**, instale do seu checkout:

```sh
go install ./cmd/heimdall
```

Ou, para só gerar o binário no diretório atual:

```sh
go build -o heimdall ./cmd/heimdall
```

**Evite `@latest` logo depois de um push.** Ele resolve para o que o
`proxy.golang.org` indexou, que leva alguns minutos para acompanhar uma tag
nova — e o sintoma é um comando recém-escrito simplesmente não existir no
binário. A versão explícita (`@v0.4.0`) e o checkout não têm esse atraso.

Para conferir o que está instalado:

```sh
heimdall --version
```

A versão sai do binário, sem precisar de `-ldflags`. Vinda de
`go install …@v0.4.0`, é a versão. Vinda de `go build` dentro do repositório, é
um pseudo-version com commit e data:

```
heimdall version v0.0.0-20260923211053-188e2045a22d+dirty
```

O sufixo **`+dirty` significa build feito com alteração não commitada** — é a
resposta direta para "por que meu binário não tem o comando que acabei de
escrever".

## Perfis

Todo comando que fala com o Azure precisa saber contra o quê. Em vez de repetir
`--account --container --key` ou `--org --project`, um arquivo `.heimdall.yaml`
guarda os apontamentos:

```yaml
profiles:
  time1-dev:
    descricao: backend de dev do time 1
    account: stterraform
    container: time1
    key: dev/app.tfstate

  devops:
    org: minhaorg
    project: MeuProjeto
```

```sh
heimdall terraform states list --profile time1-dev
heimdall terraform states show hml/api.tfstate --profile time1-dev
```

**A flag sempre vence o perfil**, que preenche só o que ficou em branco — dá
para apontar um perfil e trocar apenas a chave do state na linha de comando.

### Chamar pelo nome da aplicação: `--app` e `--env`

Os states seguem uma convenção: um container por time, uma pasta por ambiente,
um arquivo por aplicação. Em vez de escrever a `--key`, os comandos que operam
num state (`import`, `state rm`/`mv`, `states remap`) aceitam `--app` e `--env`,
e a chave é montada pelo `key_pattern` do perfil:

```yaml
profiles:
  nap:
    account: gvdasaterraformstate
    container: nap
    key_pattern: "{env}/{app}.tfstate"   # este já é o padrão quando omitido
```

```sh
heimdall terraform state rm azurerm_resource_group.rg --profile nap --env dev --app minhaapi
# opera em dev/minhaapi.tfstate
```

Só `{app}` e `{env}` são aceitos, e nome com barra, `..` ou espaço é recusado:
um engano ali apontaria para outro state. `--key` e `--app` juntos também são
recusados, em vez de um vencer o outro em silêncio. A chave montada aparece no
cabeçalho do comando, como sempre.

O arquivo é procurado no diretório atual e depois no home, ou no caminho de
`--config`. **Sem `--profile` ele nem é lido**: quem passa tudo por flag não
deve ser afetado por um arquivo quebrado no diretório.

**Nada de segredo vai nele.** Conta, container, caminho e projeto não são
segredos, e o arquivo é feito para ser versionado junto do repositório. A
decodificação é estrita: campo desconhecido vira erro, então tanto um `acccount`
digitado errado quanto um `access_key` colocado ali por engano são recusados na
hora.

## Comandos

### `terraform plan-review`

Analisa a saída de `terraform show -json` e destaca o que o plano destrói,
recria ou remove do state.

```sh
terraform plan -out=tf.plan
terraform show -json tf.plan > plan.json
heimdall terraform plan-review --plan-json plan.json
```

```
Plano gerado por Terraform v1.14.5

Resumo (recursos gerenciados)
  criar     1
  alterar   1
  destruir  1
  recriar   1

Operações destrutivas (2)
  destruir  terraform_data.to_delete   (sem bloco de configuração correspondente)
  recriar   terraform_data.to_replace  (atributo alterado não suporta update in-place)
```

O plano também pode vir pelo stdin (`--plan-json -`), e a saída pode ser JSON
(`--output json`) para ser consumida por outra ferramenta.

**Serve como gate de pipeline.** Os códigos de saída separam os motivos:

| Código | Significado |
| --- | --- |
| 0 | nada a apontar |
| 1 | erro de execução — o heimdall falhou |
| 2 | operação destrutiva encontrada |
| 3 | plano incompleto (`-target` ou mudanças adiadas) |
| 4 | drift, só com `--fail-on-drift` |

O código 3 existe porque um plano que não cobre toda a configuração não serve
como gate: a destruição pode estar justamente no que ficou de fora. Planos de
Terraform anterior a 1.8 não informam se estão completos, e nesses casos o
código 3 nunca dispara.

Os dois gates podem ser desligados com `--fail-on-destroy=false` e
`--fail-on-incomplete=false`. Quando as duas condições valem ao mesmo tempo, a
destruição tem precedência no código de saída.

**Drift.** O JSON do plano traz duas coisas diferentes: o que o plano vai fazer
e o que já mudou no provedor por fora do Terraform desde o último apply. A
segunda aparece em seção própria:

```
Mudou fora do Terraform (1)
  sumiu  azurerm_storage_account.stg

O apply vai reverter isso. Se a mudança manual era intencional,
ela precisa entrar na configuração antes.
```

É o que faz um plano surpreender: sem isso, um "update" na lista de mudanças
parece rotina quando na verdade é o Terraform desfazendo algo que alguém mexeu
no portal.

Drift é relatado sempre, mas **só reprova com `--fail-on-drift`**, desligado
por padrão — em time onde mexer no portal é rotina, reprovar por padrão
inviabilizaria a revisão. Na precedência dos códigos de saída ele fica por
último: destrutiva (2), depois plano incompleto (3), depois drift (4).

**Nenhum valor de atributo é impresso** — só endereço, tipo e operação. Um
plano real carrega senhas e referências de Key Vault em `before`/`after`, e as
entradas de drift carregam os mesmos valores; nenhuma das duas sai na saída.

### `terraform states list`

Lista os arquivos de state de um container de Blob Storage, com data de
modificação, tamanho e estado do lock. Não roda `terraform init` e não baixa o
state.

```sh
heimdall terraform states list --account stterraform --container time1
heimdall terraform states list --account stterraform --container time1 --prefix prod/
```

```
Container: https://stterraform.blob.core.windows.net/time1

AMBIENTE  STATE                MODIFICADO (UTC)  TAMANHO   LOCK
dev       dev/app.tfstate      2026-09-10 11:00  4.0 KB    livre
prod      prod/app.tfstate     2026-09-10 11:00  117.2 KB  TRAVADO

States travados (1)
  prod/app.tfstate — OperationTypePlan, por lucas@vm-build, há 3h12min, id 4a1e6bd4
```

O ambiente vem do primeiro segmento do caminho, seguindo a convenção de uma
pasta por ambiente dentro do container do time.

**Sobre o lock.** O backend `azurerm` trava o state com um lease infinito no
blob e guarda os dados de quem travou na metadata `terraformlockid`, em base64.
O comando lê os dois. Metadata de lock **sem** lease ativo é reportada como
órfã, não como lock: o Terraform limpa a metadata ao destravar, então sobra
costuma ser resquício de execução interrompida — não é caso de `force-unlock`.

**Irregularidades.** A listagem também aponta states com nome ou tamanho
suspeito, cada um deles normalmente um `terraform init` que criou state órfão
em vez de usar o certo:

| Irregularidade | O que é |
| --- | --- |
| `unexpanded-variable` | `$(…)` ou `${…}` sobrou no nome do blob |
| `backend-key-prefix` | o `key=` do `-backend-config` virou parte do caminho |
| `dangling-separator` | nome termina em `-` ou `_` antes da extensão |
| `possibly-empty` | tamanho compatível com state sem recursos |

O limite de `possibly-empty` é 300 bytes, e não é chute: um state v4 recém-criado
sem recursos tem 181 bytes medidos, e um com dois recursos simples já passa de
1500. Quem confirma é o `states show`.

### `terraform states show`

Baixa um state do container e resume o que ele rastreia.

```sh
heimdall terraform states show prod/app.tfstate --account stterraform --container time1
```

```
State      finops/finopsplatform.tfstate
Terraform  v1.9.3
Serial     147
Recursos   27 gerenciados, 1 data sources
Outputs    cosmos_endpoint, function_app_name, servicebus_connection_string

ENDEREÇO                                       PROVIDER
azurerm_cosmosdb_account.finops                registry.terraform.io/hashicorp/azurerm
azurerm_linux_function_app.finops              registry.terraform.io/hashicorp/azurerm
```

Endereços vêm remontados como o Terraform os escreve, incluindo prefixo de
módulo e chave de `count`/`for_each` — prontos para colar em um `terraform
import` ou `state mv`.

**Imprime apenas endereço, tipo e provider, nunca valor de atributo.** Um state
guarda atributos em texto puro, e senha e connection string moram ali. Dos
outputs sai só o nome, pelo mesmo motivo — note no exemplo acima que existe um
output chamado `servicebus_connection_string` cujo valor não é impresso.

**Autenticação.** Usa `DefaultAzureCredential`, que resolve nesta ordem
variáveis de ambiente, identidade gerenciada e a sessão do `az login`. Não há
opção de access key de propósito: chave passada em flag vaza no histórico do
shell, em `ps` e no log da pipeline.

Autenticar por Entra ID exige role de *data plane* — `Storage Blob Data Reader`
no container ou na account. Quem normalmente usa access key pode não ter essa
role atribuída ao próprio usuário; o sintoma é **403 na listagem**, não erro de
login.

### `terraform states rm` e `states mv`

Cirurgia de state: tirar um recurso do rastreamento, ou trocar seu endereço.
Também aceitam `state` no singular, como o terraform escreve.

```sh
heimdall terraform state rm azurerm_resource_group.rg \
  --account stterraform --container time1 --key dev/app.tfstate

heimdall terraform state mv azurerm_storage_account.stg module.app.azurerm_storage_account.stg \
  --account stterraform --container time1 --key dev/app.tfstate
```

```
Verificações
  [ok  ] state existe: finops/finopsplatform.tfstate, 85565 bytes
  [ok  ] state destravado: sem lease ativo
  [ok  ] endereço existe: azurerm_cosmosdb_sql_container.audit_logs está no state

Sai do state (1)
  azurerm_cosmosdb_sql_container.audit_logs  registry.terraform.io/hashicorp/azurerm

Dry-run: nada foi executado.

A infraestrutura no Azure continua existindo — só deixa de ser rastreada.
```

As verificações são o espelho das do `import`: lá o endereço precisa estar
**livre**, aqui precisa **existir**. No `mv`, o destino é que precisa estar
livre — mover para um endereço ocupado sobrescreveria o que estiver lá.

**A lista "Sai do state" não é enfeite.** Um endereço sem índice atinge todas
as instâncias de um `count` ou `for_each`: pedir `rm azurerm_subnet.sub` quando
existem `sub["app"]` e `sub["db"]` tira as duas. O preflight avisa e lista
cada uma antes de qualquer confirmação.

Dry-run por padrão, `--apply` para executar, e reprovação sai com código 2 sem
sugerir comando nenhum.

### `terraform states coverage`

Responde "o que aqui é Terraform e o que foi feito na mão?" por evidência, não
por convenção de nome. Cruza os resource groups de uma assinatura com o que os
states de um container rastreiam — o que decide é o id dos recursos dentro do
state, que carrega a assinatura e o resource group.

```sh
heimdall terraform states coverage \
  --subscription 92dbecc2-c36d-4af2-887d-3681969e5850 \
  --account gvdasaterraformstate --container nap --tags
```

```
Alvo
  assinatura  92dbecc2-c36d-4af2-887d-3681969e5850
  container   https://gvdasaterraformstate.blob.core.windows.net/nap
  varridos    16 resource groups, 61 states

Com state (5)
  atena-dev-rg                dev/atena-dev.tfstate
  gvpushweb-dev-rg            dev/gvpushwebapi.tfstate
  GVtopicManager-dev-rg       dev/GVtopicManagerapi.tfstate
  telemetriagvcollege-dev-rg  dev/telemetriagvcollegeapi.tfstate
  telemetriagvcollege-hml-rg  hml/telemetriagvcollegeapi.tfstate

Sem state neste container (11)
  ACR-RGRIEBLER-rg         eastus  Responsável=epravtz@gvdasa.com.br Setor=NAP
  fichascompl-dev-rg       eastus  Responsável=aubatuba@gvdasa.com.br Setor=Area 87
  ...

State rastreia resource group que não está na assinatura (2)
  testproject-dev-rg            dev/testprojectapi.tfstate
  webappdesenvolvimento-dev-rg  dev/webappdesenvolvimentoapi.tfstate
```

| Seção | O que significa |
| --- | --- |
| Com state | existe na assinatura e algum state rastreia, dizendo qual. Mais de um state no mesmo RG aparece inteiro: costuma ser divisão deliberada, às vezes é duplicata |
| Sem state neste container | existe e nenhum state rastreia — o candidato a ter sido feito à mão |
| State rastreia RG que não está na assinatura | apagado, ou movido para outra. Movido é o caso do `states remap` |

**"Sem state neste container" é exatamente isso e não mais.** Um resource group
pode ter state em outro container ou em outra conta. O relatório diz isso em vez
de concluir por você — a conclusão depende de saber quais backends o time usa.

`--tags` mostra as tags dos resource groups sem state. Sem state, a tag é o que
resta para dizer de quem é o recurso: na verificação real, `Responsável` e
`Setor` estavam preenchidos em todos.

Data source não conta como rastreio: é relido a cada plan, e contá-lo diria que
um resource group tem state quando não tem. State ilegível vira nota, nunca
silêncio — tratá-lo como vazio diria que os resource groups dele não têm state,
que é a conclusão errada e a mais cara.

Precisa de leitura na assinatura (plano de controle) **e** no container (plano
de dados). São permissões diferentes, e o comando diz qual faltou.

### `terraform states remap`

Depois de mover recursos de uma assinatura para outra — no portal, pela CLI, ou
por um portal próprio de FinOps —, o state continua com os ids antigos. O
Terraform não acha os recursos, quer criar de novo, e o apply morre com
`a resource with the ID ... already exists`.

Este comando acerta o state. Para cada recurso cujo id tem a assinatura de
origem, faz `state rm` seguido de `import` com o id novo — nunca editando o
JSON do state.

O uso mais curto é pelo container, ambiente e aplicação, mais a assinatura nova:

```sh
heimdall terraform states remap --profile nap --env dev \
  --app webappdesenvolvimentoapi \
  --to 51852c54-0000-0000-0000-000000000000
```

**Sem `--from`, a origem sai do próprio state**: é a única assinatura, além da
de destino, que aparece nos ids (só os do `--rg`, se informado). Se aparecer
mais de uma, o preflight reprova listando as candidatas, porque escolher seria
adivinhar qual foi movida. Aí entra o `--from`, ou o `--rg` para estreitar. O
state que só tem ids na assinatura de destino também reprova: já foi remapeado.

A forma completa continua valendo:

```sh
heimdall terraform states remap \
  --from 92dbecc2-c36d-4af2-887d-3681969e5850 \
  --to   7c1e0b4a-0000-0000-0000-000000000000 \
  --rg webappdesenvolvimento-dev-rg \
  --account gvdasaterraformstate --container nap \
  --key dev/webappdesenvolvimentoapi.tfstate \
  --chdir ../modulo-webapp
```

```
Alvo
  operação   remapear assinatura no state
  container  https://gvdasaterraformstate.blob.core.windows.net/nap
  state      dev/webappdesenvolvimentoapi.tfstate
  ambiente   dev
  de         92dbecc2-c36d-4af2-887d-3681969e5850
  para       7c1e0b4a-0000-0000-0000-000000000000

Verificações
  [!   ] backend fora do escopo: confirme que o storage account gvdasaterraformstate NÃO está na assinatura 92dbecc2-...
  [ok  ] state existe: dev/webappdesenvolvimentoapi.tfstate, 11202 bytes
  [ok  ] state destravado: sem lease ativo
  [ok  ] recursos a remapear: 3 de 3

Serão remapeados (3)
  azurerm_resource_group.rg[0]
    de   /subscriptions/92dbecc2-.../resourceGroups/webappdesenvolvimento-dev-rg
    para /subscriptions/7c1e0b4a-.../resourceGroups/webappdesenvolvimento-dev-rg
  ...

Dry-run: nada foi executado.
```

O id novo é derivado, não adivinhado: um move entre assinaturas preserva o nome
do resource group e dos recursos, então só o segmento da assinatura muda.

**O move precisa ter acontecido antes.** Quem confirma que o recurso existe no
destino é o próprio `terraform import`, que faz o read pelo provider. O heimdall
não checa isso no ARM de propósito: um 403 no plano de controle é
indistinguível de "o recurso não existe", e o comando travaria para quem tem só
o acesso de dados. Onde o ARM é usado (`states coverage`), o 403 vira erro
explícito em vez de lista vazia.

**`--rg` é quase sempre o que você quer.** Sem ele, a troca atinge todo recurso
do state que esteja na assinatura de origem — inclusive o que não foi movido, e
apontar o state para um id que não existe é pior que não mexer.

Os recursos do state caem em três grupos, e o dry-run mostra os três:

| Grupo | O que é | O que acontece |
| --- | --- | --- |
| Serão remapeados | a assinatura está no id como segmento de caminho | `state rm` + `import` |
| Não reescrevíveis | a assinatura aparece no id em base64, querystring ou formato do provedor | **bloqueia**: reescrever às cegas daria um id inválido |
| Não serão tocados | o id não menciona a assinatura, ou é data source | nada |

O terceiro grupo é o chato de acertar e o segundo é o motivo de ele existir:
tratar "não sei reescrever" como "não se aplica" deixaria a migração pela
metade sem ninguém notar.

O preflight também inspeciona o diretório do módulo, quando `--chdir` é
informado — e o `--apply` **exige** `--chdir`, por um motivo concreto:

| Comando | Precisa do recurso na configuração? |
| --- | --- |
| `terraform state rm` | não |
| `terraform import` | **sim**, recusa de saída |

O remap faz `rm` e depois `import`. Apontar `--chdir` para o diretório errado
faria o `rm` passar e o `import` falhar, deixando o recurso fora do state por
uma causa que era verificável antes de escrever nada. As três verificações
existem para isso:

- **módulo usa este state** — compara o lineage do `terraform state pull` com o
  do state remoto. Lineage é a identidade do state; um diretório inicializado
  contra outro backend se denuncia aqui. Reprova.
- **recursos na configuração** — procura o bloco `resource "tipo" "nome"` de
  cada alvo nos `.tf` da raiz. Reprova se faltar. Recurso dentro de `module.`
  vira aviso, porque o bloco mora no diretório do módulo e não dá para conferir
  daqui; o mesmo vale quando há `.tf.json`, que o heimdall não interpreta.
- **configuração sem a assinatura antiga** — avisa se algum `.tf` ainda cita a
  assinatura de origem. Remapear o state e deixar a configuração velha é trocar
  o problema de lugar: o próximo `plan` volta para a antiga. É aviso e não
  reprovação porque a assinatura costuma vir de variável ou de Variable Group,
  onde o heimdall não enxerga.

Com `--apply`, o state é baixado para um arquivo de backup **antes** de qualquer
escrita, e a execução para na primeira falha dizendo exatamente onde parou. Se a
falha foi no `import`, aquele recurso está fora do state e existindo no Azure —
a saída imprime o `terraform import` para fechar o buraco à mão. Resolvido o que
travou, rodar o mesmo comando outra vez continua de onde parou: os já
remapeados não aparecem mais no plano, porque o id deles deixou de ter a
assinatura antiga.

### `terraform import`

Importa um recurso existente no Azure para o state, depois de verificar que a
operação tem chance de dar certo e que é no state pretendido.

```sh
heimdall terraform import azurerm_resource_group.rg \
  /subscriptions/.../resourceGroups/app-dev-rg \
  --account stterraform --container time1 --key dev/app.tfstate
```

```
Alvo
  container  https://stterraform.blob.core.windows.net/time1
  state      dev/app.tfstate
  ambiente   dev
  endereço   azurerm_resource_group.rg
  recurso    /subscriptions/.../resourceGroups/app-dev-rg

Verificações
  [ok  ] state existe: dev/app.tfstate, 85565 bytes
  [ok  ] state destravado: sem lease ativo
  [ok  ] endereço livre: azurerm_resource_group.rg não está no state
  [ok  ] conteúdo do state: 27 recursos gerenciados, 1 data sources

Dry-run: nada foi executado.
```

**Dry-run por padrão.** Sem `--apply`, só verifica e mostra os comandos
equivalentes. As verificações vêm dos modos de falha reais:

| Verificação | Por quê |
| --- | --- |
| state existe | se não existe, a chave do backend está errada |
| state destravado | com lock ativo o import esperaria e estouraria |
| endereço livre | se já está no state, import é a operação errada |
| conteúdo do state | state vazio avisa: pode ser o backend errado |

Reprovou, sai com código 2 e não sugere comando nenhum — sugerir seria convidar
a contornar a checagem.

**O `terraform init` nunca é executado pelo heimdall**, nem com `--apply`. O
diretório (`--chdir`) precisa já estar inicializado contra o backend certo;
reconfigurar backend de diretório alheio pode migrar state, e isso não cabe num
comando cuja proposta é ser seguro. O `init` equivalente aparece no dry-run para
você rodar.

**Se você usa Git Bash ou MSYS**, prefixe com `MSYS_NO_PATHCONV=1`:

```sh
MSYS_NO_PATHCONV=1 heimdall terraform import azurerm_resource_group.rg /subscriptions/...
```

Esses shells convertem argumento iniciado em `/` para caminho do Windows, e todo
id de recurso do Azure começa com `/subscriptions/` — o id chegaria como
`C:/Program Files/Git/subscriptions/...`. O comando detecta e recusa com essa
explicação, em vez de deixar o provider falhar sem dizer por quê.

### `pipeline diagnose`

Lê um log de pipeline e aponta as falhas que reconhece, com causa provável e o
que fazer. Quando o log traz dado suficiente, monta o comando de correção.

```sh
heimdall pipeline diagnose --log build.log
terraform plan 2>&1 | heimdall pipeline diagnose --log -
heimdall pipeline diagnose --url 'https://dev.azure.com/minhaorg/MeuProjeto/_build/results?buildId=123'
heimdall pipeline diagnose --run 123 --profile devops
```

**Direto da execução, sem baixar log.** Com `--url` (o link copiado da barra de
endereço do portal) ou `--run` (o buildId, com `--org`/`--project` ou
`--profile`), o heimdall lê a timeline da execução, acha as tasks que falharam
e baixa só o log delas:

```
Projeto: https://dev.azure.com/minhaorg/MeuProjeto
Execução: infra-app #20261013.4 (buildId 123)
  branch: main
  resultado: falhou

=== Task que falhou: Terraform Apply  (job Terraform)
(backend lido do log da task anterior "Terraform Init")
Log: execução 123, log 5 (Terraform Apply) (7 linhas)
Backend da execução: stexemplo/meutime/dev/app.tfstate
...
Falharam sem log próprio (1) — o que o Azure DevOps registrou:
  [Job] Testes lentos
    erro: The job running on agent X ran longer than the maximum time of 60 minutes.
```

O init roda numa task e o plan/apply que quebra roda em outra, então o log da
task que falhou quase nunca traz o backend. Quando falta, as tasks anteriores
do mesmo job são lidas só para extraí-lo — da mais próxima para a mais
distante, parando na primeira que tem `-backend-config`, porque misturar
campos de dois inits montaria um state que não existe.

Nós que falharam **sem log** (timeout de job, agente perdido, task que nem
começou) aparecem com a mensagem que o próprio Azure DevOps registrou. Um job
que só falhou porque uma task dele falhou não se repete: quem explica é a task.

O link pode ser de `dev.azure.com` ou de `*.visualstudio.com`. Link de release
clássico (`_releaseProgress`) é recusado: tem outra API e outro modelo de log.
Se `--org`/`--project` contradizem o link, é erro — escolher um em silêncio
diagnosticaria a execução de outro projeto.

O carimbo de tempo que o agente põe em cada linha (e o BOM do começo do
arquivo) é removido antes da análise, então o mesmo vale para o `--log` com um
arquivo do "Download logs" do portal. Antes disso, o endereço do recurso não
era achado nesses arquivos e o `import` saía sem comando.

`-o markdown` gera o relatório no formato do resumo da execução (abaixo).

```
21 achado(s): 19 erro(s), 2 aviso(s)

[erro] Recurso já existe no Azure, fora do state  (resource-already-exists)
  Causa: O recurso existe no Azure mas o state não o conhece, então o Terraform
  tenta criar de novo e o Azure recusa.
  O que fazer: Importar o recurso para o state, ou remover do Azure antes de recriar.
  Ocorrências (2):
    linha 63: Error: a resource with the ID "/subscriptions/…" already exists…
      address=azurerm_resource_group.rg[0]  resource_id=/subscriptions/…
  Comandos sugeridos (confira antes de rodar):
    terraform import 'azurerm_resource_group.rg[0]' '/subscriptions/…'
```

Ocorrências da mesma assinatura são agrupadas: seis variáveis não declaradas na
mesma execução são um problema, não seis.

**O comando sai pronto.** A task `TerraformTaskV4` imprime a linha de comando
do `terraform init` antes de executar, com o `-backend-config` completo. O
`diagnose` lê isso e passa a saber contra qual state corrigir:

```
Backend da execução: stterraform/time1/hml/app.tfstate

...
  Comandos sugeridos (confira antes de rodar):
    terraform import 'azurerm_resource_group.rg[0]' '/subscriptions/…'
    heimdall terraform import 'azurerm_resource_group.rg[0]' '/subscriptions/…' --account stterraform --container time1 --key hml/app.tfstate
```

A segunda linha é o passo inteiro: o log entra, o comando de correção sai, sem
ninguém descobrir qual state era. **Sem o log do init, nenhum comando do
heimdall é montado** — só o `terraform import` cru, porque inventar o backend
seria pior que não sugerir.

**Como passo de pipeline.** Com `--fail-on-findings`, o próprio build que
quebrou imprime a causa:

```yaml
- script: terraform plan -out=tf.plan 2>&1 | tee $(Agent.TempDirectory)/tf.log
  displayName: Terraform Plan

- script: heimdall pipeline diagnose --log $(Agent.TempDirectory)/tf.log
  displayName: Diagnóstico da falha
  condition: failed()
```

A flag faz o passo sair com **código 2** quando há achado de erro. Aviso de
depreciação não reprova: aparece em execução saudável e derrubaria a pipeline
sem haver o que corrigir agora.

Para o log do `init` entrar na análise junto com o da falha, concatene os dois
arquivos — é dele que vem o backend.

**Diagnóstico publicado na página da execução.** O template
[`pipelines/templates/heimdall-diagnose.yml`](pipelines/templates/heimdall-diagnose.yml)
é um passo com `condition: failed()` para o fim do job: instala o heimdall,
roda `diagnose --url` contra a própria execução e publica o markdown na aba de
resumo com `##vso[task.uploadsummary]`. Quem abre a execução que quebrou vê a
causa e o comando de correção sem rodar nada.

```yaml
steps:
  - ...  # init, plan, apply
  - template: pipelines/templates/heimdall-diagnose.yml@heimdall
    parameters:
      heimdallVersion: vX.Y.Z
```

Dentro da pipeline a autenticação é o `System.AccessToken` do job, mapeado como
`SYSTEM_ACCESSTOKEN` no `env` do passo. Não é PAT: vence quando o job acaba, é
mascarado pelo agente, e só é usado quando `TF_BUILD` também está definido — um
token esquecido no shell local não troca a identidade dos comandos em
silêncio. Fora da pipeline, continua o `DefaultAzureCredential`.

A saída vai para arquivo, nunca para o stdout do passo: o agente interpreta
`##vso[` no stdout como comando, e a evidência é texto de log alheio.

> Ainda não rodou numa pipeline de verdade. O `--url` e o `--run` têm teste com
> a API simulada; falta confirmar contra a API real que o log da task que falhou
> já está disponível enquanto o job ainda roda.

**Credencial do backend em texto puro.** Uma das assinaturas é de segurança: o
Azure DevOps troca por `***` o valor de variável marcada como secreta, então um
`-backend-config=access_key=` com valor inteiro no log significa que a variável
**não** está marcada — e a chave ficou escrita no log de quem tem acesso à
execução.

O achado nunca reimprime o valor. A evidência sai redigida e os detalhes
guardam só o nome do parâmetro e o tamanho:

```
linha 8: terraform init -backend-config=access_key=<70 caracteres omitidos> …
  parametro=access_key  tamanho=70
```

O catálogo atual reconhece doze assinaturas, todas derivadas de falhas reais
(onze de Terraform e uma de deploy em IIS on-premises):

| Assinatura | O que é |
| --- | --- |
| `resource-already-exists` | recurso existe no Azure, fora do state — gera o `terraform import` |
| `leaked-backend-secret` | credencial do backend em texto puro no log (variável não marcada como secreta) |
| `undeclared-variable` | `-var` para variável que o módulo raiz não declara |
| `provider-schema-mismatch` | código usa bloco/argumento que a versão do provider não tem |
| `cdn-custom-domain-cname` | custom domain não destrói porque o CNAME ainda aponta |
| `resource-group-not-found` | data source aponta para RG inexistente |
| `azure-resource-not-found` | data source consultou recurso que não existe |
| `parent-resource-not-found` | 404 `ParentResourceNotFound` |
| `invalid-storage-account-name` | nome fora das regras do Azure — diz qual regra quebrou |
| `missing-pipeline-input` | input obrigatório da task do Azure DevOps vazio |
| `iis-object-not-found` | deploy em IIS: app pool ou site não existe no servidor de destino. Independe do idioma do Windows; verificado só com mensagem em português |
| `deprecated-argument` | aviso: vai virar erro no próximo major do provider |

**Nada é executado.** Os comandos sugeridos são impressos para você conferir e
rodar. Sem `--fail-on-findings` o comando sempre sai com 0 quando funciona:
diagnosticar não é reprovar.

Erros que são só consequência (`TerraformPlanFailed`, `failed with exit code 1`)
ficam fora do catálogo de propósito: aparecem em toda falha e não apontam para
causa nenhuma.

### `pipeline variables`

Inspeciona os Variable Groups de um projeto do Azure DevOps.

```sh
heimdall pipeline variables list --org minhaorg --project MeuProjeto
heimdall pipeline variables show terraform-dev --org minhaorg --project MeuProjeto
```

```
Projeto: https://dev.azure.com/minhaorg/MeuProjeto

ID  NOME           TIPO       VARIÁVEIS  SECRETAS  MODIFICADO (UTC)
7   cofre-prod     Key Vault  1          1         2026-08-01 09:30
2   terraform-dev  comum      3          1         2026-09-10 11:00
```

```
Variable Group  terraform-dev (id 2)
Variáveis       3, sendo 1 secretas

VARIÁVEL           SECRETA
AMBIENTE           não
ARM_CLIENT_SECRET  SIM
backendKey         não

Valores omitidos. Use --show-values para ver os das variáveis não secretas.
```

**Segredo não marcado.** A listagem aponta variáveis cujo nome indica segredo
mas que não estão marcadas como secretas:

```
21 variável(is) com nome de segredo sem estarem marcadas como secretas, em 13 grupo(s):
  docker-gvdasa (2)
  GVPushweb-Api-dev-GVdasa (3)
  ...
```

A diferença é concreta: variável marcada como secreta o Azure DevOps mascara em
log e não devolve pela API; não marcada, é legível por quem tem acesso ao grupo
e aparece inteira em qualquer `echo`.

É heurística sobre o nome, então erra para os dois lados e o relatório fala em
suspeita, não em conclusão. Duas exclusões vieram de falsos positivos reais:
`PublicKey` (chave pública existe para ser pública) e nomes com `expir`
(`docker_expiration_pat` guarda a validade do PAT, não o PAT).

**Valores não saem por padrão.** Um Variable Group é um repositório de
segredos, e variável que ninguém marcou como secreta frequentemente guarda
coisa que deveria ser. Revelar exige `--show-values`, e a saída avisa para não
mandar isso para log de pipeline.

Mesmo com `--show-values`, valor de variável secreta nunca aparece — a API do
Azure DevOps devolve `null` para essas, então não existe o que revelar. O
comando não tem como vazar um segredo marcado como tal.

**Autenticação por Entra ID**, a mesma dos comandos de Terraform: localmente
basta `az login`. Não há opção de PAT, pelo mesmo motivo de não haver access
key no acesso ao Storage — é segredo de longa duração que vaza em histórico de
shell e em log.

Quem roda precisa de acesso de leitura aos Variable Groups do projeto. Se o
token não tiver o escopo certo, o Azure DevOps responde **HTTP 203 com a página
de login** em vez de 401; o comando reconhece esse caso e explica, em vez de
mostrar "nenhum Variable Group encontrado".

### `pipeline references`

Depois de mover recursos de uma assinatura para outra, o tfstate é só uma das
coisas que continuam apontando para a antiga. Este comando procura as outras, em
três lugares:

```sh
heimdall pipeline references \
  --subscription 92dbecc2-c36d-4af2-887d-3681969e5850 \
  --org gvdasa --project NAP --chdir ../modulo
```

```
Alvo
  assinatura  92dbecc2-c36d-4af2-887d-3681969e5850
  projeto     https://dev.azure.com/gvdasa/NAP
  varridos    61 service connections, 67 Variable Groups, 0 arquivos

Variable Groups (library) (9)
  GVhub-Orquestrador-dev-GVdasa         ServiceConnection  o valor cita a assinatura
  WebAppDesenvolvimento-Api-dev-GVdasa  ServiceConnection  o valor cita a assinatura
  ...

Não verificáveis: variáveis secretas (38)
  ...

Limites desta varredura
  9 variável(is) de library citam a assinatura, mas nenhuma das 61 service
  connections do projeto aponta para ela. A conexão citada pode estar em outro
  projeto, ter sido apagada, ou não aparecer nesta listagem

Nada foi alterado. O heimdall não escreve em Variable Group nem em service
connection: a alteração é sua.
```

| Origem | Como procura |
| --- | --- |
| service connections | pelo campo `data.subscriptionId`, não pelo nome. Nome citando a assinatura sem o campo apontar para ela vira achado próprio: é nome desatualizado |
| Variable Groups (library) | no valor e no nome de cada variável |
| repositório | linha por linha em `.tf`, `.tfvars`, `.yml`, `.yaml`, `.json`, com arquivo e linha; pula `.git`, `.terraform` e `node_modules` |

**Somente leitura, por decisão.** A API de atualização de Variable Group é um
`PUT` que substitui o mapa inteiro de variáveis, e a de leitura devolve `null`
no valor das secretas — um GET seguido de PUT apagaria os segredos do grupo. O
`az pipelines variable-group variable update` não tem esse problema (ele altera
só a variável indicada), mas quem decide o que alterar é quem conhece o efeito.

**Nenhum valor é impresso.** Valor de variável pode ser connection string com a
assinatura no meio, e a saída de um comando acaba em log de pipeline. O que sai
é o endereço: grupo e variável, conexão e campo, arquivo e linha.

**Variável secreta aparece como não verificável**, em seção própria. A API
devolve `null` no valor dessas, então não há como saber se citam a assinatura —
contá-las como limpas seria afirmar o que não se sabe.

**A contagem de "varridos" não é enfeite.** "Nenhuma referência" em cima de zero
grupos não é resposta, e com tudo zerado o comando diz isso em vez de parecer
tranquilizador.

Com `--skip-devops` varre só o repositório, sem nuvem nenhuma. Com `--also`
procura outros textos além do GUID — nome de service connection, nome da
assinatura.

### `pipeline connections`

Lista as service connections do projeto e separa as que dependem de segredo com
validade das que não dependem de nada.

```sh
heimdall pipeline connections list --org minhaorg --project MeuProjeto
```

```
NOME                    TIPO            AUTENTICAÇÃO                CREDENCIAL  PRONTA
arm-federada            azurerm         WorkloadIdentityFederation  não vence   sim
arm-com-secret          azurerm         ServicePrincipal            vence       sim
docker-hub              dockerregistry  UsernamePassword            ?           sim

Dependem de segredo com validade (1)
  arm-com-secret  ServicePrincipal
```

**A data de validade não aparece, e não é omissão.** A API do Azure DevOps não
expõe nenhuma: o objeto `ServiceEndpoint` tem `authorization.scheme`,
`isReady`, tipo e dono, e mais nada sobre expiração. O segredo por trás da
conexão vive no Entra ID (app registration) ou no provedor externo.

O que o comando responde é a pergunta anterior e mais acionável: **quais
conexões dependem de algo que vence**. Conexão do Azure por federação de
identidade de carga de trabalho não tem segredo e não vence — migrar resolve o
problema em vez de adiá-lo.

Esquema que o catálogo não conhece vira `?`, nunca "não vence": dizer que algo
é permanente quando não é seria o pior erro possível aqui.

Também aponta as conexões que o Azure DevOps não considera prontas
(`isReady: false`), que costumam ser credencial já inválida.

**Nenhum parâmetro de autorização é lido** — a struct nem declara o campo
`parameters`, então `serviceprincipalid`, `tenantid` e companhia não chegam a
entrar no programa.

### `net check`

Diagnóstico rápido de rede e ambientes: testa **em paralelo**, a partir da
máquina onde roda, se um ambiente responde. Serve para "a aplicação subiu?",
"o agente alcança o banco?", "o certificado vence quando?".

```sh
heimdall net check --profile cliente-prod
heimdall net check --check tls=api.exemplo.com --check http=https://api.exemplo.com/health
```

```
Perfil: cliente-prod
Origem: agente-01 (6 checagens em paralelo)

ok     dns         api.exemplo.com               18ms  20.1.2.3, 20.1.2.4
ok     tls         api.exemplo.com:443          322ms  vence em 2027-03-07 (99 dias) · api.exemplo.com · emissor … · TLS 1.3
ok     http        https://api.exemplo.com/health 524ms  HTTP 200 · certificado vence em 99 dias
ok     postgres    db.exemplo.com:5432           41ms  Postgres respondeu; aceita TLS
FALHA  tcp         10.0.0.5:3389               5001ms  sem resposta em 5s: firewall/NSG descartando o pacote, ou host fora do ar
FALHA  dns         interno.exemplo.com            6ms  o nome "interno.exemplo.com" não resolve (DNS sem registro)

Resumo: 4 ok, 0 aviso(s), 2 falha(s)
```

As checagens ficam num bloco `checks` do perfil — um perfil por cliente ou
ambiente, no seu `.heimdall.yaml`:

```yaml
profiles:
  cliente-prod:
    checks:
      - {type: dns,        target: api.exemplo.com}
      - {type: tls,        target: api.exemplo.com, warn_days: 20}
      - {type: http,       target: https://api.exemplo.com/health, expect_status: 200}
      - {type: http,       target: http://site.exemplo.com, follow: true}
      - {type: tls,        target: portal.interno, ca_file: ca-cliente.pem}
      - {type: tcp,        target: 10.0.0.5:3389, name: rdp, timeout: 10s}
      - {type: postgres,   target: db.exemplo.com}
      - {type: sqlserver,  target: sql.exemplo.com}
      - {type: mysql,      target: mysql.exemplo.com}
      - {type: redis,      target: cache.exemplo.com:6380}
      - {type: rabbitmq,   target: mq.exemplo.com}
      - {type: servicebus, target: ns.servicebus.windows.net}
```

| Tipo | O que prova | Porta padrão |
| --- | --- | --- |
| `dns` | o nome resolve; aponta quando todos os IPs são privados (private endpoint, VPN) | — |
| `tcp` | a porta aceita conexão | obrigatória |
| `tls` | handshake, cadeia confiável, nome certo, dias até vencer — e, quando falha, por quê | 443 |
| `http` | status e latência, como um curl; `follow: true` segue redirecionamentos (curl -L); avisa `http://` sem HTTPS e certificado vencendo | — |
| `postgres` | Postgres responde (SSLRequest) e se aceita TLS | 5432 |
| `mysql` | MySQL/MariaDB responde (cumprimento do servidor) e se recusa esta origem | 3306 |
| `sqlserver` | SQL Server responde (PRELOGIN), versão e exigência de criptografia | 1433 |
| `redis` | Redis responde a PING, e se exige senha | 6379 (6380 liga TLS) |
| `rabbitmq` | AMQP 0-9-1 responde | 5672 (5671 liga TLS) |
| `servicebus` | AMQP 1.0 sobre TLS responde (Service Bus, Event Hubs) | 5671 |

**Por que o certificado falha.** O `tls` (e o `http` em HTTPS) não para em
"não confiável": diz qual é o problema, e lista todos quando há mais de um.

| Problema | O que significa |
| --- | --- |
| `missing-intermediate` | o servidor não envia o intermediário. Navegador abre (busca sozinho pelo AIA), mas curl, Java, .NET e agentes de pipeline falham. O heimdall baixa o intermediário pelo AIA só para confirmar o diagnóstico; a correção é configurar a cadeia completa (fullchain) no servidor |
| `self-signed` | autoassinado |
| `unknown-authority` | a raiz não é confiável nesta máquina: CA interna do cliente (use `ca_file`) ou raiz ausente |
| `expired` / `expired-intermediate` | o certificado, ou um intermediário enviado pelo servidor, venceu |
| `hostname-mismatch` | o certificado não vale para o nome acessado; mostra para quais vale |
| `legacy-tls` | o servidor só negocia TLS 1.0/1.1 (aviso) |

Porta que responde sem falar TLS (HTTP puro na 443) aparece como tal, e não
como erro de handshake genérico. Com `-v`, cada checagem lista a cadeia como o
servidor enviou, com emissor e validade de cada certificado:

```
FALHA  tls   portal.exemplo.com:443   812ms  cadeia incompleta: o servidor não envia o intermediário "R11" …
       nomes do certificado: portal.exemplo.com
       cadeia enviada pelo servidor (1):
         0  portal.exemplo.com  ← emitido por R11  · vence 2027-01-10 (44 dias)
         —  R11  ← FALTANDO no servidor (baixado pelo AIA só para o diagnóstico)
```

**CA interna de cliente.** `ca_file` aponta o certificado **público** da CA
(PEM), relativo ao `.heimdall.yaml`; nas checagens avulsas, `--ca-file`. A CA
é somada às raízes do sistema, não as substitui. Um arquivo com chave privada
é recusado.

**Porta aberta não é serviço no ar.** Um balanceador, um proxy ou outro
serviço podem aceitar a conexão. As checagens de banco e fila falam o começo
do protocolo e só dão ok quando o serviço certo responde.

**Nenhuma checagem autentica**, e o perfil não aceita usuário nem senha — a
decodificação estrita recusa um `password`. URL com usuário/senha ou com
parâmetro de segredo (`code` de Function, `sig` de SAS, `token`…) também é
recusada, e a query nunca aparece no relatório.

**Recusado não é sem resposta.** "Conexão recusada" quer dizer que o host
está lá e nada escuta na porta; "sem resposta" aponta firewall/NSG descartando
o pacote. É a pista que mais encurta a investigação.

**A origem importa.** O mesmo alvo responde do agente da pipeline e não do seu
notebook. O relatório diz de qual máquina rodou; para testar a rede do agente,
rode como passo da pipeline.

Códigos de saída: **0** tudo ok (avisos não reprovam), **2** alguma falha,
**3** só avisos com `--fail-on-warn`. `-o json` para outra ferramenta
consumir, `--timeout` (padrão 5s, sobrescrevível por checagem) e `--parallel`
(padrão 16).

## Desenvolvimento

```sh
go test ./...
go vet ./...
gofmt -l .
```

As fixtures de plano em `internal/terraform/testdata/` são saídas reais de
`terraform show -json`, não JSON escrito à mão. O
[README de testdata](internal/terraform/testdata/README.md) explica como
regenerá-las — usam `terraform_data`, que é embutido no Terraform e não exige
provider externo nem credencial de nuvem.

O acesso ao Azure fica atrás da interface `azure.BlobLister`, então a lógica
que classifica states é testada com um lister falso, sem nuvem. O adapter do
SDK é a única parte que fala com o Azure de verdade, e é deliberadamente fina.

O repositório versiona tudo em LF (ver `.gitattributes`). Sem isso, um clone em
Windows com `core.autocrlf=true` deixa a cópia de trabalho em CRLF e o `gofmt`
acusa todo arquivo como mal formatado.

## Estado atual

| Módulo | Situação |
| --- | --- |
| `terraform plan-review` | funcionando, coberto por testes |
| `terraform states list` | funcionando, verificado contra um container real com 57 states; aponta 4 tipos de irregularidade |
| `terraform states show` | funcionando, verificado contra um state real de 27 recursos |
| `terraform import` | preflight verificado contra state real; o `--apply` tem teste de integração com terraform e backend local, mas ainda não rodou contra o Azure |
| `terraform states rm` / `mv` | preflight verificado contra state real; `--apply` com teste de integração em backend local |
| `terraform states coverage` | verificado contra 16 resource groups e 61 states reais; 5 com state, 11 sem, 2 rastreando RG ausente |
| `terraform states remap` | plano verificado contra um move real: os 3 ids novos existem na assinatura de destino. O `--apply` só tem teste com runner falso |
| `pipeline diagnose` | funcionando, 12 assinaturas cobrindo um corpus de 12 falhas reais. `--run`/`--url` e o template de pipeline só têm teste com a API simulada |
| `pipeline variables` | verificado contra uma organização real de 63 grupos; aponta segredo não marcado |
| `pipeline connections` | verificado contra 61 service connections reais; separa o que vence do que não vence |
| `net check` | DNS, TCP, TLS e HTTP verificados contra alvos públicos reais, inclusive os casos de certificado do badssl.com (cadeia incompleta, autoassinado, raiz não confiável, vencido, nome errado, TLS 1.0). SQL Server verificado contra o gateway do Azure SQL; os demais bancos e filas só têm teste com servidor simulado |
| `pipeline references` | verificado contra a organização real: 61 conexões, 67 Variable Groups; achou 9 grupos citando uma assinatura migrada |

Quatro lacunas conhecidas:

- O `pipeline diagnose --run`/`--url` e o template `heimdall-diagnose.yml`
  ainda não rodaram contra a API real. O formato das respostas (build,
  timeline, log em texto com carimbo de tempo) vem da referência da API 7.1,
  não de uma execução de verdade.

- A leitura da metadata `terraformlockid` do `states list` só tem teste
  unitário. Na verificação contra um lease real o blob tinha sido travado por
  fora do Terraform, então não havia metadata para ler.
- O catálogo de assinaturas não cobre **state lock preso**. Não há nenhum caso
  desses no corpus, e escrever a assinatura sem um log real seria chute.
- O `states remap --apply` ainda não rodou contra um move de verdade. O plano
  foi verificado contra um caso real: `dev/webappdesenvolvimentoapi.tfstate`
  aponta para uma assinatura que já não tem o resource group, e os três ids
  novos que o comando monta existem todos na assinatura de destino. Falta a
  execução, que precisa do diretório do módulo inicializado contra o backend.

Como exercitar cada parte está em [TESTING.md](TESTING.md). Convenções e
princípios do projeto estão em [CLAUDE.MD](CLAUDE.MD); o que vem
pela frente, em [ROADMAP.md](ROADMAP.md).
