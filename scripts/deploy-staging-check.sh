#!/usr/bin/env bash
# Decide se o deploy de staging pode pular o build (só mudou k8s/) ou se precisa
# construir e testar a imagem de GITHUB_SHA.
#
# Pular o build não é pular a promoção: uma mudança só em k8s/ que altera o pod
# template do Rollout faz o Argo CD criar um ReplicaSet de preview e pausar em
# BlueGreenPause (autoPromotionEnabled: false). Os passos "(k8s only)" do
# deploy-staging.yaml esperam esse preview e o promovem; este script só decide o
# build.
#
# Uso: scripts/deploy-staging-check.sh   (no passo "Check if k8s-only changes" do
# deploy-staging.yaml)
#
# A base do diff é o último commit implantado com sucesso em staging, não o push
# anterior (github.event.before): se um deploy falhou antes de promover a imagem
# (E2E vermelho, abort, timeout), o push seguinte precisa levar o código dele,
# mesmo que ele próprio só mude k8s/. O último deploy é o head_sha do run
# bem-sucedido mais recente deste workflow na branch em que o passo DEPLOY_STEP
# terminou com sucesso: um run que pulou o build e não achou preview para promover
# também fecha em "success", mas tem esse passo "skipped", então não conta; um run
# só de k8s/ que promoveu conta, porque a imagem dele é a mesma da base.
#
# A concurrency do workflow (grupo deploy-staging, sem cancelar o run em andamento)
# mantém só um run pendente e descarta o mais antigo: o commit do run descartado
# não se perde porque o diff do run seguinte parte do último deploy, não do push
# anterior. Por isso a concurrency só vale junto com esta base.
#
# Falha segura: sem base (API indisponível ou sem permissão, nenhum deploy
# achado, passo renomeado) ou com a base fora da história de GITHUB_SHA, o build é
# completo.
#
# Grava em GITHUB_OUTPUT k8s_only=true|false (build, E2E e override de imagem
# pulados) e o motivo em GITHUB_STEP_SUMMARY.
#
# Variáveis: GITHUB_REPOSITORY, GITHUB_SHA, GITHUB_OUTPUT (obrigatórias); GH_TOKEN
# (para o gh; o job precisa de actions: read); PUSH_BEFORE (github.event.before, só
# para o aviso de divergência); DEPLOY_EXCLUDE_RUN_ID (o run atual); DEPLOY_WORKFLOW
# (padrão deploy-staging.yaml); DEPLOY_BRANCH (padrão main); DEPLOY_STEP (padrão
# "Promote to Stable"); DEPLOY_MAX_RUNS (runs bem-sucedidos consultados, padrão 30).
set -euo pipefail

WORKFLOW="${DEPLOY_WORKFLOW:-deploy-staging.yaml}"
BRANCH="${DEPLOY_BRANCH:-main}"
STEP="${DEPLOY_STEP:-Promote to Stable}"
MAX_RUNS="${DEPLOY_MAX_RUNS:-30}"
EXCLUDE_RUN_ID="${DEPLOY_EXCLUDE_RUN_ID:-}"
PUSH_BEFORE="${PUSH_BEFORE:-}"
SHA_RE='^[0-9a-f]{40}$'

: "${GITHUB_REPOSITORY:?GITHUB_REPOSITORY obrigatória}"
: "${GITHUB_SHA:?GITHUB_SHA obrigatória}"
: "${GITHUB_OUTPUT:?GITHUB_OUTPUT obrigatória}"

summary() {
	if [[ -n "${GITHUB_STEP_SUMMARY:-}" ]]; then
		echo "$1" >>"$GITHUB_STEP_SUMMARY"
	fi
}

# decide <k8s_only> <motivo>
decide() {
	echo "k8s_only=$1" >>"$GITHUB_OUTPUT"
	echo "$2"
	summary "$2"
	exit 0
}

# Imprime o head_sha do último deploy concluído; nada se não achar ou se a API falhar.
last_deployed_sha() {
	local runs id sha promoted
	runs=$(gh api -X GET "repos/${GITHUB_REPOSITORY}/actions/workflows/${WORKFLOW}/runs" \
		-f branch="$BRANCH" -f event=push -f status=success -f per_page="$MAX_RUNS" \
		--jq '.workflow_runs[] | "\(.id) \(.head_sha)"') || return 0
	while read -r id sha; do
		[[ -n "$id" ]] || continue
		[[ "$id" != "$EXCLUDE_RUN_ID" ]] || continue
		promoted=$(gh api "repos/${GITHUB_REPOSITORY}/actions/runs/${id}/jobs?per_page=100" |
			jq -r --arg step "$STEP" \
				'[.jobs[].steps[]? | select(.name == $step and .conclusion == "success")] | length') || return 0
		if [[ "$promoted" =~ ^[1-9][0-9]*$ && "$sha" =~ $SHA_RE ]]; then
			echo "$sha"
			return 0
		fi
	done <<<"$runs"
}

BASE=$(last_deployed_sha)

if [[ -z "$BASE" ]]; then
	echo "::warning::Último deploy de staging não encontrado (${WORKFLOW}, passo \"${STEP}\"): build completo."
	decide false "Último deploy de staging não encontrado: build completo."
fi

if ! git merge-base --is-ancestor "$BASE" "$GITHUB_SHA" 2>/dev/null; then
	echo "::warning::O último deploy de staging (${BASE:0:7}) não está na história de ${GITHUB_SHA:0:7}: build completo."
	decide false "Último deploy de staging (\`${BASE:0:7}\`) fora da história de \`${GITHUB_SHA:0:7}\`: build completo."
fi

if [[ -n "$PUSH_BEFORE" && "$BASE" != "$PUSH_BEFORE" ]]; then
	echo "::warning::Staging está em ${BASE:0:7}, não no push anterior (${PUSH_BEFORE:0:7}): um deploy entre eles não chegou a promover a imagem. As mudanças são comparadas com ${BASE:0:7}."
	summary "⚠️ Staging está em \`${BASE:0:7}\`, não no push anterior (\`${PUSH_BEFORE:0:7}\`): um deploy entre eles não chegou a promover a imagem."
fi

CHANGED_FILES=$(git diff --name-only "$BASE" "$GITHUB_SHA")
if [[ -z "$CHANGED_FILES" ]]; then
	decide false "Nenhuma diferença para o último deploy de staging (\`${BASE:0:7}\`), como numa re-execução: build completo."
fi

NON_K8S_FILES=$(grep -v '^k8s/' <<<"$CHANGED_FILES" || true)
if [[ -z "$NON_K8S_FILES" ]]; then
	decide true "Desde o último deploy de staging (\`${BASE:0:7}\`) só mudou k8s/: build e E2E pulados (staging segue na imagem de \`${BASE:0:7}\`), mas o Argo CD aplica os manifests de \`${GITHUB_SHA:0:7}\` e o preview, se houver, é conferido e promovido."
fi

decide false "Mudanças que entram na imagem desde o último deploy de staging (\`${BASE:0:7}\`): build e deploy de \`${GITHUB_SHA:0:7}\`."
