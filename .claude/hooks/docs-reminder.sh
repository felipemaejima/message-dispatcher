#!/bin/sh
# Stop/SubagentStop hook (AGENTS.md › Docs current): when the branch changed behaviour
# files but no doc, ask the agent once to update the docs before it stops.
# ponytail: any doc change on the branch silences it; per-file mapping if that proves too coarse.

# Second stop after the reminder: let it go.
grep -Eq '"stop_hook_active" *: *true' && exit 0

base=$(git merge-base HEAD origin/main 2>/dev/null) || base=HEAD
files=$({ git diff --name-only "$base"; git ls-files --others --exclude-standard; } 2>/dev/null)

behaviour=$(printf '%s\n' "$files" | grep -E '^(cmd/|internal/|compose[^/]*\.ya?ml$|Makefile$|Dockerfile$|\.github/workflows/)' | grep -v '_test\.go$')
docs=$(printf '%s\n' "$files" | grep -E '^(README\.md|docs/|GLOSSARY\.md|\.env\.example|payload\.json)')

[ -n "$behaviour" ] && [ -z "$docs" ] || exit 0

cat <<'JSON'
{"decision": "block", "reason": "Docs current (AGENTS.md): esta branch mudou arquivos de comportamento e nenhum doc. Atualize o que a mudança afeta (README.md, docs/specs/, docs/api/, GLOSSARY.md, docs/adr/, .env.example, payload.json) ou, se nada muda para quem lê, diga isso ao usuário e encerre."}
JSON
