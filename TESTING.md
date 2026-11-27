# Como testar

Dois níveis independentes: a **suíte automatizada**, que não toca em nuvem
nenhuma, e a **verificação manual** de cada comando contra um ambiente de
verdade.

Comece pela suíte. Ela é rápida e pega quebra de código; a verificação manual
existe para confirmar o que só aparece contra o serviço real.

---

## 1. Suíte automatizada

### Pré-requisitos

| O quê | Para quê | Sem isso |
| --- | --- | --- |
| Go 1.25+ | tudo | nada roda |
| `terraform` no PATH | 6 testes de integração | eles se marcam como *skip*, o resto passa |

**Não precisa de Azure, nem de `az login`, nem de rede.** Todo acesso a serviço
está atrás de interface e é exercitado com dublê.

### Rodar

```sh
go build ./...
go vet ./...
gofmt -l .
go test ./... -count=1
```

O `gofmt -l .` deve sair **vazio**. Se listar arquivos, ou o código está
desformatado, ou seu checkout veio em CRLF — veja a seção de problemas comuns.

Com cobertura:

```sh
go test ./internal/... ./cmd/... -cover -count=1
```

Referência do que é normal hoje: 345 casos passando, cobertura de 93% em
`internal/core`, 91% em `internal/pipeline`, 88% em `internal/terraform`, 85% em
`internal/azure` e 70% em `cmd/heimdall`.

### A armadilha do *skip*

Seis testes executam o `terraform` de verdade (em backend local, sem nuvem) e se
marcam como *skip* quando o binário não está no PATH. **Skip conta como
sucesso**, então uma suíte "verde" sem terraform não provou o caminho de escrita.

Para conferir que eles rodaram mesmo:

```sh
go test ./internal/terraform/ -run "ExecImporter|ExecState" -v -count=1
```

Se aparecer `SKIP`, instale o terraform antes de confiar no resultado. O CI faz
essa checagem automaticamente e reprova o build se o teste pular.

---

## 2. Preparar o ambiente para a verificação manual

### Autenticação

Todos os comandos que falam com Azure ou Azure DevOps usam a identidade do
ambiente. Localmente:

```sh
az login
```

Não existe opção de access key nem de PAT em nenhum comando. Se o `az` não
estiver no PATH da sessão onde você roda o heimdall, a autenticação falha — em
Windows, o instalador só atualiza o PATH de shells abertos depois dele.

### Permissões

| Comando | Precisa de |
| --- | --- |
| `terraform states list/show/rm/mv/remap`, `terraform import` | role de *data plane* no Storage: `Storage Blob Data Reader` para ler, `Storage Blob Data Contributor` para o `--apply` |
| `terraform states coverage` | o data plane acima **e** leitura na assinatura (`Reader`). São permissões diferentes, e o comando diz qual faltou |
| `pipeline references` | leitura dos Variable Groups e das service connections do projeto; com `--skip-devops`, nada |
| `pipeline variables`, `pipeline connections` | leitura dos Variable Groups / service connections do projeto |
| `terraform plan-review`, `pipeline diagnose --log` | nada — leem arquivo local |
| `net check` | nada além de rede até os alvos |
| `pipeline diagnose --run`/`--url` | leitura de build no projeto (`Build (Read)`). Dentro da pipeline, a identidade do build já tem |

Quem usa access key no dia a dia frequentemente **não tem** a role de data plane
atribuída ao próprio usuário. O sintoma é **403 na listagem**, não erro de login.

### Perfil (opcional, mas poupa digitação)

Crie um `.heimdall.yaml` no diretório onde você trabalha:

```yaml
profiles:
  meutime:
    descricao: backend de Terraform do time
    account: minhastorageaccount
    container: meutime

  meutime-dev:
    account: minhastorageaccount
    container: meutime
    key: dev/app.tfstate

  devops:
    org: minhaorg
    project: MeuProjeto
```

Nada de segredo vai nele. Campo desconhecido é recusado, então um `acccount`
digitado errado aparece na hora.

---

## 3. Verificar os comandos que só leem

Nenhum deles altera nada. Pode rodar em qualquer ambiente, inclusive produção.

### `pipeline diagnose` — não precisa de nuvem

O mais fácil de começar, porque só lê um arquivo:

```sh
heimdall pipeline diagnose --log internal/pipeline/testdata/pipeline_log_misto.txt
```

Esperado: 21 achados em 10 assinaturas, e dois comandos `terraform import`
montados com endereço e ID preenchidos.

Com um log seu:

```sh
heimdall pipeline diagnose --log logs-raw/meu-log.txt
```

`logs-raw/` é ignorado pelo git de propósito — log de pipeline costuma carregar
subscription ID e, às vezes, segredo que caiu no stdout.

### `pipeline diagnose --url` — a primeira verificação real ainda está pendente

Pegue uma execução que **falhou** num passo de Terraform e copie o link da barra
de endereço:

```sh
heimdall pipeline diagnose --url 'https://dev.azure.com/<org>/<projeto>/_build/results?buildId=<id>'
```

O que conferir, nessa ordem — cada item é uma suposição que só a API real
confirma:

1. **A task certa.** O cabeçalho `=== Task que falhou:` deve nomear a mesma
   task que aparece em vermelho no portal.
2. **O backend.** Se a execução tem init numa task e plan/apply em outra, deve
   aparecer `(backend lido do log da task anterior "...")` e o
   `Backend da execução:` igual ao `-backend-config` do init.
3. **O endereço.** Num caso de "already exists", os detalhes devem trazer
   `address=` preenchido. Se vier sem, o carimbo de tempo do log da API tem
   formato diferente do esperado (`2026-10-13T12:00:00.1234567Z `).
4. **Execução em andamento.** Rode de novo com o link de uma execução ainda
   rodando que já tenha uma task falhada: o log dela precisa vir — é disso que
   o template de pipeline depende.

Para o template, inclua `pipelines/templates/heimdall-diagnose.yml` num job de
teste com um passo `exit 1` depois do init, e confira a aba de resumo da
execução.

### `terraform plan-review` — precisa de terraform, não de nuvem

```sh
terraform plan -out=tf.plan
terraform show -json tf.plan > plan.json
heimdall terraform plan-review --plan-json plan.json
echo "código de saída: $?"
```

Os códigos importam: **0** nada a apontar, **2** destruição, **3** plano
incompleto, **4** drift (só com `--fail-on-drift`). Para testar sem gerar plano,
use as fixtures:

```sh
heimdall terraform plan-review --plan-json internal/terraform/testdata/plan_mixed.json                 # sai 2
heimdall terraform plan-review --plan-json internal/terraform/testdata/plan_no_changes.json            # sai 0
heimdall terraform plan-review --plan-json internal/terraform/testdata/plan_targeted_incomplete.json   # sai 3
heimdall terraform plan-review --plan-json internal/terraform/testdata/plan_com_drift.json --fail-on-drift  # sai 4
```

### `terraform states list` — inventário do container

```sh
heimdall terraform states list --account minhastorageaccount --container meutime
```

Confira três coisas na saída: o cabeçalho diz o container certo, a coluna LOCK
reflete a realidade, e a seção de irregularidades aponta o que você reconhece
como problema.

### `terraform states show` — conteúdo de um state

```sh
heimdall terraform states show dev/app.tfstate --profile meutime
```

Baixa o state. **Nenhum valor de atributo é impresso**, só endereço, tipo e
provider — mas o arquivo em si passa pela memória do processo, então trate como
leitura de dado sensível: não redirecione para log compartilhado.

### `terraform states coverage` — o que é Terraform e o que foi na mão

Somente leitura, e precisa das duas permissões: leitura na assinatura (plano de
controle) e no container (plano de dados).

```sh
heimdall terraform states coverage --subscription <assinatura> \
  --account <conta> --container <container> --tags
```

O que conferir:

1. **A linha "varridos".** `0 resource groups` é assinatura errada, não
   assinatura vazia; `0 states` faz tudo aparecer como sem state. O comando
   avisa nos dois casos.
2. **Com state** — confirme que o state listado é o que você esperava. Dois
   states no mesmo RG aparecem os dois: costuma ser divisão deliberada, às
   vezes é duplicata.
3. **Sem state neste container** — a lista de candidatos a "feito à mão".
   Antes de concluir, confira se o time usa outro container ou outra conta de
   armazenamento: o comando só enxerga o backend que você passou.
4. **State rastreia RG que não está na assinatura** — apagado ou movido. Movido
   é o caso do `states remap`.
5. **Limites desta varredura** — state ilegível aparece aqui. Ele não conta
   como "sem state": não deu para ler, e isso é diferente.

Leva alguns segundos porque baixa cada state do container (61 states deram
~11 s na verificação real).

### `pipeline references` — onde a assinatura ainda é citada

Somente leitura, e é o passo que fecha a migração: o `states remap` acerta o
state, este diz o que mais ficou apontando para a assinatura antiga.

```sh
heimdall pipeline references --subscription <assinatura-antiga> \
  --org <organização> --project <projeto> --chdir <repo>
```

O que conferir:

1. **A linha "varridos".** Se vier `0 service connections, 0 Variable Groups`,
   a resposta não vale — confira `--org`/`--project`. O comando avisa quando
   nada foi varrido.
2. **Variable Groups (library).** Cada achado é grupo e variável. O valor não
   aparece de propósito; abra no portal para ver.
3. **Service connections.** O achado vem do campo `data.subscriptionId`. Se
   aparecer `nome` em vez de `subscriptionId`, é nome desatualizado: o nome cita
   a assinatura mas a conexão aponta para outra.
4. **Não verificáveis: variáveis secretas.** A API devolve `null` no valor
   dessas. Se alguma guarda a assinatura, esta varredura não alcança.
5. **Limites desta varredura.** É aqui que sai o descasamento entre library e
   conexões, que vale olhar antes de trocar valor.

Sem nuvem, para testar a parte de repositório em qualquer máquina:

```sh
heimdall pipeline references --subscription <guid> --skip-devops --chdir .
```

O heimdall não altera Variable Group nem service connection. Para alterar,
`az pipelines variable-group variable update` altera só a variável indicada e
preserva as secretas do grupo.

### `net check` — rede, sem credencial nenhuma

Não precisa de `az login`: só de rede. Comece por alvos públicos, que provam o
comando sem depender do seu ambiente:

```sh
heimdall net check --check dns=dev.azure.com --check tls=dev.azure.com \
  --check http=https://expired.badssl.com --check tls=wrong.host.badssl.com \
  --check tcp=127.0.0.1:1
```

Esperado: DNS e TLS ok; o `expired` e o `wrong.host` em FALHA com o motivo
("fora do período de validade", "o nome não bate"); a porta 1 com "conexão
recusada". Código de saída 2.

Os casos de cadeia, cada um com o problema que deve aparecer:

```sh
heimdall net check -v \
  --check tls=incomplete-chain.badssl.com \
  --check tls=self-signed.badssl.com \
  --check tls=untrusted-root.badssl.com \
  --check tls=tls-v1-0.badssl.com:1010 \
  --check http=http://http.badssl.com \
  --check tls=example.com:80
```

Esperado, na ordem: cadeia incompleta com o intermediário "FALTANDO no
servidor"; autoassinado; raiz não confiável sugerindo `ca_file`; aviso de TLS
1.0; aviso de site sem HTTPS; "não fala TLS".

Depois, um perfil com `checks` de um ambiente seu. **A verificação pendente é
a de banco e fila**: para cada tipo, um alvo que você sabe que está no ar deve
dar ok com o nome do serviço no detalhe ("Postgres respondeu", "SQL Server
respondeu (versão …)"). Se um deles der "não respondeu ao protocolo" num
serviço que funciona, é diferença entre a especificação e o servidor real —
traga a saída.

Rode também de dentro de um agente da pipeline (um passo `script` com o
mesmo comando): é lá que "funciona no meu notebook" costuma deixar de valer.

### `pipeline variables` e `pipeline connections`

```sh
heimdall pipeline variables list --org minhaorg --project MeuProjeto
heimdall pipeline connections list --org minhaorg --project MeuProjeto
```

O `variables list` não lê valor nenhum, só contagens. O `variables show <grupo>`
lista nomes; valor só com `--show-values`, e **nunca** o de variável secreta.

```sh
# não use isto em log de pipeline
heimdall pipeline variables show meugrupo --profile devops --show-values
```

---

## 4. Verificar os comandos que escrevem

São quatro: `terraform import`, `terraform states rm`, `terraform states mv` e
`terraform states remap`. Todos são **dry-run por padrão** e só executam com
`--apply`.

### Ordem segura

1. **Sempre o dry-run primeiro**, sem `--apply`. Leia o bloco "Alvo" e confirme
   container, state e ambiente antes de qualquer coisa.
2. **Em dev antes de qualquer outro ambiente.** Não existe comando que impeça
   você de apontar para produção; o que existe é o cabeçalho dizendo para onde.
3. O diretório de `--chdir` precisa estar **já inicializado** contra o backend
   certo. O heimdall nunca roda `terraform init` — ele mostra o comando
   equivalente no dry-run, e rodar é seu.

### Dry-run

```sh
heimdall terraform import azurerm_resource_group.rg \
  /subscriptions/.../resourceGroups/app-dev-rg \
  --profile meutime-dev
```

```sh
heimdall terraform states rm azurerm_resource_group.rg --profile meutime-dev
heimdall terraform states mv azurerm_storage_account.stg module.app.azurerm_storage_account.stg --profile meutime-dev
```

Reprovou o preflight, sai com **código 2** e não imprime comando nenhum. Os
motivos possíveis:

| Verificação | Reprova quando |
| --- | --- |
| state existe | a chave do backend está errada |
| state destravado | tem lease ativo — o terraform ficaria esperando |
| endereço livre (import) | o recurso já está no state |
| endereço existe (rm/mv) | não há o que remover ou mover |
| destino livre (mv) | sobrescreveria o que está lá |

No `rm`, confira a lista **"Sai do state"** antes de prosseguir: endereço sem
índice atinge todas as instâncias de um `count`/`for_each`.

### Executar

Só depois do dry-run limpo:

```sh
heimdall terraform states rm azurerm_resource_group.rg --profile meutime-dev --apply
```

Existe um intervalo entre o preflight e a execução em que outra pessoa pode
travar o state. Nesse caso quem reclama é o terraform, com a mensagem dele.

### `terraform states remap` — depois de um move entre assinaturas

Este é o único comando que faz várias escritas numa execução, e por isso tem um
roteiro próprio.

**Pré-requisito que não é opcional:** o move dos recursos já tem que ter
acontecido. O `remap` não move nada; ele só acerta o state. Se os recursos ainda
estiverem na assinatura antiga, o `import` não acha nada no id novo e o state
fica com buraco.

Descubra a assinatura que está no state hoje — ela aparece nos ids do dry-run:

```sh
heimdall terraform states remap \
  --from <assinatura-antiga> --to <assinatura-nova> \
  --rg <nome-do-resource-group> \
  --profile meutime-dev --chdir ../modulo
```

O `--chdir` é **obrigatório** no `--apply`, e com ele o preflight ganha três
verificações do diretório:

| Verificação | Reprova quando |
| --- | --- |
| módulo usa este state | o lineage do diretório não é o do state remoto, ou não há state lá (falta `terraform init`) |
| recursos na configuração | algum alvo não tem bloco `resource` nos `.tf` da raiz |
| configuração sem a assinatura antiga | nunca reprova — avisa se algum `.tf` ainda cita a assinatura de origem |

A segunda é a que importa mais: o `terraform import` recusa recurso que não está
na configuração, e o `state rm` antes dele já teria tirado do state.

O que conferir no dry-run, nesta ordem:

1. **O aviso do backend.** O heimdall não consegue verificar isso: se o storage
   account do state estiver no RG que foi movido, o state desaparece no meio da
   operação e não há como corrigir depois. Quem confirma é você.
2. **"Serão remapeados"** — compare cada par `de`/`para`. Só o segmento da
   assinatura deve mudar; nome de RG e de recurso ficam iguais.
3. **"Mencionam a assinatura em formato não reescrevível"**, se aparecer. Isso
   **bloqueia** (código 2) de propósito: esses ids precisam de tratamento à mão
   antes, e seguir sem eles deixaria a migração pela metade.
4. **"Não serão tocados"** — confira se algo que *deveria* ser remapeado caiu
   aqui. A causa mais comum é o `--rg` com nome errado.

Use `--rg` quase sempre. Sem ele a troca atinge todo recurso do state que esteja
na assinatura de origem, movido ou não.

Com `--apply`, o state é baixado para `<key>.<timestamp>.backup.tfstate` antes
de qualquer escrita (`--backup-dir` muda onde). Guarde esse arquivo até o
`terraform plan` voltar limpo.

```sh
heimdall terraform states remap \
  --from <assinatura-antiga> --to <assinatura-nova> \
  --rg <nome-do-resource-group> \
  --profile meutime-dev --chdir ../modulo --apply
```

**Se parar no meio**, leia a fase:

| Parou na fase de | Onde o recurso está | O que fazer |
| --- | --- | --- |
| `rm` | ainda no state, com o id antigo | resolver a causa e rodar de novo |
| `import` | **fora do state**, existindo no Azure | rodar o `terraform import` que a saída imprime, ou rodar o comando de novo |

Em ambos os casos, rodar o mesmo comando outra vez continua de onde parou: quem
já foi remapeado não casa mais com o `--from`.

**Fechamento:** `terraform plan` no módulo. O resultado esperado é nenhuma
mudança. Se aparecer criação de recurso que já existe, algum id ficou errado — o
backup é o caminho de volta.

---

## 5. Problemas comuns

**`gofmt -l .` lista todos os arquivos.** Sua cópia de trabalho está em CRLF. O
repositório é versionado em LF (`.gitattributes`), mas com `core.autocrlf=true`
no Windows um clone antigo pode ter ficado em CRLF — e aí o `gofmt` acusa todo
arquivo, mesmo com o conteúdo commitado correto.

Para confirmar que é só isso, veja se o `gofmt` reclama apenas do `^M`:

```sh
gofmt -d cmd/heimdall/main.go | cat -A | head
```

Para corrigir, **com a árvore limpa** (o comando reescreve arquivos a partir do
git):

```sh
git add --renormalize .
```

Se depois disso o `gofmt` continuar reclamando, o índice foi normalizado mas a
cópia de trabalho não. Aí apague os arquivos afetados e restaure do git:

```sh
for f in $(git ls-files); do file "$f" | grep -q CRLF && rm "$f"; done
git checkout -- .
```

**`unknown flag: --account` num subcomando que deveria existir.** Binário
desatualizado. Confira e reinstale do checkout:

```sh
heimdall --version
go install ./cmd/heimdall
```

Se o `--version` termina em `+dirty`, o binário foi construído com alteração não
commitada.

**403 ao listar blobs.** Falta role de *data plane* (`Storage Blob Data Reader`),
não é problema de login.

**"o Azure DevOps devolveu a página de login".** É o HTTP 203: o token não tem o
escopo certo. Normalmente a assinatura do `az login` não está no tenant ligado à
organização.

**O ID do recurso virou `C:/Program Files/Git/subscriptions/...`.** Git Bash e
MSYS convertem argumento que começa com `/`. Prefixe:

```sh
MSYS_NO_PATHCONV=1 heimdall terraform import azurerm_resource_group.rg /subscriptions/...
```

**`go install …@latest` entrega um binário sem o comando novo.** O proxy do Go
leva alguns minutos para indexar. Use a versão explícita (`@v0.2.0`) ou instale
do checkout.
