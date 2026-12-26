# Kubernetes para dev e prod sem instalação no host

Pesquisa do ticket #9 (filho do mapa #1). Data: 2026-12-26.

## Resposta

**K8s é opcional e fica adiado. Compose continua sendo o único alvo de dev e de prod. K8s entra como um "perfil de laboratório" depois que o Compose de prod estiver de pé.**

Setup recomendado para quando entrar, com tudo rodando em container e só o Docker no host:

| Peça | Escolha | Por quê |
|---|---|---|
| Cluster | **k3d**, rodado pela imagem oficial `ghcr.io/k3d-io/k3d` com `/var/run/docker.sock` montado | Tem imagem oficial (o kind não tem). Cria registry local junto com o cluster. O k3s já vem com metrics-server, Traefik e local-path. |
| kubectl | imagem oficial `registry.k8s.io/kubectl:vX.Y.Z` | Publicada pelo projeto Kubernetes. Sem binário no host. |
| Manifests do serviço | **Kustomize** (`kubectl apply -k`) | Já vem embutido no kubectl, então não pede ferramenta nova. Base + overlay cobre dev/lab sem template. Helm só se fosse distribuir o chart para terceiros. |
| Autoscaling dos workers | **KEDA**, instalado via YAML com `kubectl apply --server-side` (sem Helm) | Escala pelo tamanho da fila, que é o gargalo de verdade. HPA por CPU não mede backlog. |
| Postgres no cluster | **CloudNativePG** (operador), instalado por manifest | É o caminho K8s-nativo, com failover e réplicas. Vale como aprendizado. Em prod, Postgres continua no Compose ou gerenciado. |
| Redis no cluster | StatefulSet simples com a imagem oficial `redis` | Evita depender do catálogo Bitnami, que virou legado/pago em 2025. |

Make targets ficariam como os de Go (`docker run --rm ...`): `k8s-up`, `k8s-down`, `kubectl` e `k8s-apply`.

**Custos de manter os dois em paralelo:**

1. **Duas descrições do mesmo deploy**: `docker-compose.yml` e `k8s/` (Deployments, Services, ScaledObjects). Toda env nova ou serviço novo passa a ser editado em dois lugares. Dá para mitigar gerando o ConfigMap a partir do `.env.example` (`configMapGenerator` do Kustomize).
2. **Socket do Docker montado no container do k3d**: isso equivale a root no host. Aceitável em máquina de dev, não em servidor compartilhado.
3. **Mais peças para aprender e manter**: operadores (CNPG, KEDA) com CRDs e matriz de versão. O KEDA 2.21, por exemplo, é testado com K8s 1.34–1.36.
4. **Prod em K8s não cabe na regra "só Docker no host"**. O k3d é ferramenta de dev local. Um cluster de prod de verdade pede k3s instalado na VM ou um cluster gerenciado. Por isso o Compose segue como alvo de prod.

**O que o Compose não faz**: autoscaling. `deploy.replicas` é uma contagem fixa, então escalar para 10k+/s no Compose é `--scale worker=N` na mão. Esse é o ganho real do K8s+KEDA, e é o critério para promover K8s de "lab" para "primeira classe": quando escalar manualmente virar dor medida.

## Evidência

### kind vs k3d

- O kind roda clusters "using Docker container 'nodes'" e "was primarily designed for testing Kubernetes itself, but may be used for local development or CI" ([README do kind](https://github.com/kubernetes-sigs/kind)).
- O kind é instalado por binário de release, `go install sigs.k8s.io/kind@v0.33.0` ou gerenciadores de pacote. A doc não oferece imagem de container ([quick start](https://kind.sigs.k8s.io/docs/user/quick-start/)). Verificação própria em 2026-12-26: `ghcr.io/kubernetes-sigs/kind` não é pública. Rodar sem instalar exigiria algo como `go run sigs.k8s.io/kind@...` dentro do container `golang` com o socket montado (inferência, não testado).
- O kind não exige kubectl. Imagens locais entram com `kind load docker-image`, e `extraPortMappings` expõe portas ao host ([quick start](https://kind.sigs.k8s.io/docs/user/quick-start/)).
- O k3d é "a lightweight wrapper to run k3s ... in docker" ([k3d.io](https://k3d.io/stable/)) e pede Docker >= 20.10.5 ([README do k3d](https://github.com/k3d-io/k3d)).
- O k3d tem imagem oficial: verificação própria com `docker manifest inspect ghcr.io/k3d-io/k3d:5` (último release v5.9.0). O uso com o socket montado (`-v /var/run/docker.sock:/var/run/docker.sock`) aparece numa thread da comunidade Rancher, não na doc oficial ([Rancher Slack archive](https://slack-archive.rancher.com/t/13549316/grey-question-what-would-be-the-best-option-to-create-cluste)).
- O k3d cria registry junto com o cluster (`k3d cluster create mycluster --registry-create mycluster-registry`) e já configura o containerd para puxar dele ([registries](https://k3d.io/stable/usage/registries/)).
- O k3s empacota coredns, traefik, local-storage e metrics-server como AddOns, além do servicelb ([packaged components](https://docs.k3s.io/installation/packaged-components)). O metrics-server é o que o HPA por CPU precisa ([HPA](https://kubernetes.io/docs/tasks/run-application/horizontal-pod-autoscale/)).

### kubectl e helm em container

- Verificação própria: `registry.k8s.io/kubectl:v1.35.0` existe (manifest list multi-arch). O registry.k8s.io é o registry da comunidade Kubernetes ([registry.k8s.io](https://github.com/kubernetes/registry.k8s.io)).
- O Helm não publica imagem oficial. Ele se instala por binário, script ou gerenciadores de pacote não suportados pelo projeto ([install](https://helm.sh/docs/intro/install/)). Imagens como `alpine/helm` são de terceiros. É mais um motivo para evitar Helm.

### Helm vs Kustomize

- Chart é "a collection of files that describe a related set of Kubernetes resources", com templates "written in the Go template language" ([charts](https://helm.sh/docs/topics/charts/)).
- "Since 1.14, kubectl also supports the management of Kubernetes objects using a kustomization file", aplicado com `kubectl apply -k`. Uma base "has no knowledge of an overlay and can be used in multiple overlays" ([kustomization](https://kubernetes.io/docs/tasks/manage-kubernetes-objects/kustomization/)).
- Conclusão (inferência): para um serviço próprio com 2–3 Deployments, Kustomize não acrescenta ferramenta e não pede templating.

### Autoscaling: KEDA vs HPA

- HPA: `desiredReplicas = ceil[currentReplicas × currentMetricValue / desiredMetricValue]`. Métricas de recurso vêm do `metrics.k8s.io` ("usually provided by ... Metrics Server"), e externas vêm do `external.metrics.k8s.io`, que precisa de um adapter ([HPA](https://kubernetes.io/docs/tasks/run-application/horizontal-pod-autoscale/)).
- Escala a zero no HPA puro é Beta desde a v1.37 (gate `HPAScaleToZero`, ligado por padrão) e só vale para métricas object/external, "not available for resource metrics" ([HPA](https://kubernetes.io/docs/tasks/run-application/horizontal-pod-autoscale/)).
- O KEDA trabalha "alongside Kubernetes' existing Horizontal Pod Autoscaler rather than replacing it". O operador faz 0↔1, e o metrics-apiserver expõe as métricas externas para o HPA ([conceitos](https://keda.sh/docs/latest/concepts/)).
- Scaler RabbitMQ: `mode: QueueLength` ("number of messages in the queue") funciona com AMQP. `MessageRate` e afins exigem `protocol: http` (API de gerenciamento, porta 15672). `value` é o limiar por réplica ([rabbitmq-queue](https://keda.sh/docs/latest/scalers/rabbitmq-queue/)).
- Scaler Redis Streams: com `consumerGroup`, usa `pendingEntriesCount` (XPENDING). Sem ele, usa `streamLength` (XLEN). `lagCount` (XINFO GROUPS) exige Redis 7+ e é a opção que permite escalar a zero ([redis-streams](https://keda.sh/docs/latest/scalers/redis-streams/)).
- Instalação: Helm, ou YAML com `kubectl apply --server-side -f .../keda-2.21.0.yaml`. "KEDA 2.21 is tested with Kubernetes 1.34–1.36" ([deploy](https://keda.sh/docs/latest/deploy/)).
- Inferência: o worker deste projeto é limitado por I/O (chamadas de rede a provedores), então CPU é um proxy ruim de backlog. `QueueLength` (ou `lagCount`) com `value` próximo do throughput alvo por réplica (~1k/s × janela de polling) é a métrica direta. Os dois scalers cobrem as duas opções de broker ainda em aberto no mapa.

### Postgres e Redis no cluster

- O CloudNativePG gerencia Postgres primary/standby integrado à API do K8s, "Instead of relying on external high-availability tools (like Patroni...)". Faz failover, réplicas de leitura e rolling updates, e oferece CRDs `Backup`, `ScheduledBackup` e `Pooler` ([README do CNPG](https://github.com/cloudnative-pg/cloudnative-pg)). Instala por manifest com server-side apply ou pelo chart oficial ([installation](https://cloudnative-pg.io/documentation/1.24/installation_upgrade), [charts](https://github.com/cloudnative-pg/charts)).
- O RabbitMQ tem operador oficial que "automates provisioning, management, and operations of RabbitMQ clusters running on Kubernetes" ([operator overview](https://www.rabbitmq.com/kubernetes/operator/operator-overview)).
- Bitnami: desde 28/08/2025 as imagens Debian saíram de `docker.io/bitnami` para `docker.io/bitnamilegacy`, sem updates. O tier gratuito novo é só `:latest`, "intended for development purposes only". Os charts seguem Apache 2 ([Broadcom](https://community.broadcom.com/tanzu/blogs/beltran-rueda-borrego/2025/08/18/how-to-prepare-for-the-bitnami-changes-coming-soon), [bitnami/charts#36215](https://github.com/bitnami/charts/issues/36215)). Por isso a recomendação é usar a imagem oficial `redis` num StatefulSet próprio em vez do chart Bitnami.
- Gerenciado (RDS e afins) tira o estado do cluster, mas foge do "self-hosted". Fica como opção de prod, fora do escopo de aprendizado.

### Compose

- "`replicas` specifies the number of containers that should be running at any given time". A spec não tem autoscaling ([deploy spec](https://docs.docker.com/reference/compose-file/deploy/)).
