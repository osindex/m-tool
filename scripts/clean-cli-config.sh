#!/usr/bin/env sh
# MCore Offline CLI Config Cleaner (macOS / Linux)
# Usage: sh scripts/clean-cli-config.sh [all|codex|claude|agy|ego-lite]
set -eu

TARGET="${1:-all}"
case "$TARGET" in
  all|codex|claude|agy|ego-lite) ;;
  *)
    echo "Usage: sh $0 [all|codex|claude|agy|ego-lite]" >&2
    exit 1
    ;;
esac

if command -v python3 >/dev/null 2>&1; then
  PY="python3"
elif command -v python >/dev/null 2>&1 && python -c "import sys; sys.exit(0 if sys.version_info[0] >= 3 else 1)" >/dev/null 2>&1; then
  PY="python"
else
  echo "Error: python3 is required for safe JSON/TOML cleanup." >&2
  exit 1
fi

"$PY" - "$TARGET" <<'PYEOF'
import json, os, shutil, sys, time

target = sys.argv[1].lower()
home = os.path.expanduser("~")
stamp = time.strftime("%Y%m%d-%H%M%S")

def check_regular(path):
    if not os.path.lexists(path):
        return False
    if os.path.islink(path):
        raise SystemExit(f"Refusing to modify symlink: {path}")
    if os.path.isdir(path):
        raise SystemExit(f"Target path is a directory: {path}")
    return True

def backup(path):
    bak = f"{path}.clean-backup.{stamp}"
    shutil.copy2(path, bak)
    print(f"[backup] {bak}")

def clean_codex():
    cfg = os.path.join(home, ".codex", "config.toml")
    if check_regular(cfg):
        raw = open(cfg, "r", encoding="utf-8").read()
        norm = raw.replace("\r\n", "\n")
        low_all = norm.lower()
        if "# managed by mcore" in low_all or "[model_providers.mcore_custom]" in low_all or 'model_provider = "mcore_custom"' in low_all:
            backup(cfg)
            out, in_sec, skip = [], False, False
            for line in norm.split("\n"):
                tr = line.strip()
                lo = tr.lower()
                if tr.startswith("[") and tr.endswith("]"):
                    in_sec = True
                    skip = lo == "[model_providers.mcore_custom]"
                    if not skip:
                        out.append(line)
                    continue
                if in_sec:
                    if not skip:
                        out.append(line)
                    continue
                if tr.startswith("# Managed by MCore"):
                    continue
                if lo.startswith("model_provider") and '"mcore_custom"' in lo:
                    continue
                if lo.startswith("model") and lo[5:].lstrip().startswith("="):
                    continue
                out.append(line)
            joined = "\n".join(out).strip()
            if not joined:
                os.remove(cfg)
                print(f"[clean] removed {cfg}")
            else:
                open(cfg, "w", encoding="utf-8").write(joined + "\n")
                print(f"[clean] stripped MCore section from {cfg}")

    auth = os.path.join(home, ".codex", "auth.json")
    if check_regular(auth):
        raw = open(auth, "r", encoding="utf-8").read()
        if raw.strip():
            data = json.loads(raw)
            if not isinstance(data, dict):
                raise SystemExit(f"Corrupt non-object JSON in {auth}, aborting.")
            changed = False
            for k in ("OPENAI_API_KEY", "OPENAI_BASE_URL"):
                if k in data:
                    del data[k]
                    changed = True
            if changed:
                backup(auth)
                if not data:
                    os.remove(auth)
                    print(f"[clean] removed {auth}")
                else:
                    open(auth, "w", encoding="utf-8").write(json.dumps(data, indent=2) + "\n")
                    print(f"[clean] stripped API keys from {auth}")

    for k in ("OPENAI_API_KEY", "OPENAI_BASE_URL", "CODEX_HOME"):
        if os.environ.get(k):
            print(f"[warn] lingering env var: {k}")

def clean_claude():
    cfg = os.path.join(home, ".claude", "settings.json")
    if check_regular(cfg):
        raw = open(cfg, "r", encoding="utf-8").read()
        if raw.strip():
            data = json.loads(raw)
            if not isinstance(data, dict):
                raise SystemExit(f"Corrupt non-object JSON in {cfg}, aborting.")
            changed = False
            if "model" in data:
                del data["model"]
                changed = True
            env = data.get("env")
            if isinstance(env, dict):
                for k in (
                    "ANTHROPIC_BASE_URL",
                    "ANTHROPIC_AUTH_TOKEN",
                    "ANTHROPIC_API_KEY",
                    "ANTHROPIC_MODEL",
                    "ANTHROPIC_DEFAULT_SONNET_MODEL",
                    "ANTHROPIC_DEFAULT_OPUS_MODEL",
                    "ANTHROPIC_DEFAULT_HAIKU_MODEL",
                    "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC",
                ):
                    if k in env:
                        del env[k]
                        changed = True
                if not env:
                    del data["env"]
            if changed:
                backup(cfg)
                if not data:
                    os.remove(cfg)
                    print(f"[clean] removed {cfg}")
                else:
                    open(cfg, "w", encoding="utf-8").write(json.dumps(data, indent=2) + "\n")
                    print(f"[clean] stripped gateway env from {cfg}")

    bak_marker = os.path.join(home, ".claude", ".mcore-claude-env.bak.json")
    if check_regular(bak_marker):
        os.remove(bak_marker)

    for k in ("ANTHROPIC_BASE_URL", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_API_KEY", "ANTHROPIC_MODEL"):
        if os.environ.get(k):
            print(f"[warn] lingering env var: {k}")

def clean_agy():
    cfg = os.path.join(home, ".gemini", "antigravity-cli", "settings.json")
    if check_regular(cfg):
        raw = open(cfg, "r", encoding="utf-8").read()
        if raw.strip():
            data = json.loads(raw)
            if not isinstance(data, dict):
                raise SystemExit(f"Corrupt non-object JSON in {cfg}, aborting.")
            changed = False
            for k in ("configuredBy", "configuredAt"):
                if k in data:
                    del data[k]
                    changed = True
            if changed:
                backup(cfg)
                if not data:
                    os.remove(cfg)
                    print(f"[clean] removed {cfg}")
                else:
                    open(cfg, "w", encoding="utf-8").write(json.dumps(data, indent=2) + "\n")
                    print(f"[clean] stripped MCore marker from {cfg}")

def clean_ego():
    cfg = os.path.join(home, ".ego-lite", "mcore-proxy.json")
    if check_regular(cfg):
        backup(cfg)
        os.remove(cfg)
        print(f"[clean] removed {cfg}")

if target in ("all", "codex"):
    clean_codex()
if target in ("all", "claude"):
    clean_claude()
if target in ("all", "agy"):
    clean_agy()
if target in ("all", "ego-lite"):
    clean_ego()
print("Done.")
PYEOF
