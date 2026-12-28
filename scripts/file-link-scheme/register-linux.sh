#!/usr/bin/env bash
set -euo pipefail

SCHEME="mindfs-open"
DISPLAY_NAME="MindFS Open"
UNINSTALL=0

while [[ $# -gt 0 ]]; do
  case "$1" in
    --scheme)
      SCHEME="${2:-}"
      shift 2
      ;;
    --display-name)
      DISPLAY_NAME="${2:-}"
      shift 2
      ;;
    --uninstall)
      UNINSTALL=1
      shift
      ;;
    -h|--help)
      cat <<'USAGE'
Usage: register-linux.sh [--scheme <name>] [--display-name <label>] [--uninstall]

Registers (or unregisters) a silent Linux XDG URL scheme handler backed by
~/.local/bin/<scheme>.sh and ~/.local/share/applications/<scheme>.desktop.
USAGE
      exit 0
      ;;
    *)
      echo "Unknown argument: $1" >&2
      exit 1
      ;;
  esac
done

if [[ ! "$SCHEME" =~ ^[a-zA-Z][a-zA-Z0-9+.-]*$ ]]; then
  echo "Invalid scheme name: $SCHEME" >&2
  exit 1
fi

HANDLER="$HOME/.local/bin/${SCHEME}.sh"
DESKTOP_DIR="$HOME/.local/share/applications"
DESKTOP_NAME="${SCHEME}.desktop"
DESKTOP_FILE="${DESKTOP_DIR}/${DESKTOP_NAME}"

if [[ "$UNINSTALL" -eq 1 ]]; then
  if [[ -f "$DESKTOP_FILE" ]]; then
    rm -f "$DESKTOP_FILE"
    echo "Removed desktop entry: $DESKTOP_FILE"
  else
    echo "Desktop entry not found: $DESKTOP_FILE"
  fi
  if command -v update-desktop-database >/dev/null 2>&1; then
    update-desktop-database "$DESKTOP_DIR" >/dev/null 2>&1 || true
  fi
  echo "Handler script left intact (remove manually if desired): $HANDLER"
  exit 0
fi

mkdir -p "$HOME/.local/bin" "$DESKTOP_DIR"

if [[ ! -f "$HANDLER" ]]; then
  cat <<'EOF' > "$HANDLER"
#!/usr/bin/env bash
set -euo pipefail

RAW_URL="${1:-}"
[[ -z "$RAW_URL" ]] && exit 0

urldecode() {
  local s="${1//\\/\\\\}"
  s="${s//%/\\x}"
  printf '%b' "$s"
}

QUERY=""
if [[ "$RAW_URL" == *\?* ]]; then
  QUERY="${RAW_URL#*\?}"
  QUERY="${QUERY%%#*}"
fi

PROJECT_PATH=""
FILE_WITH_POS=""
if [[ -n "$QUERY" ]]; then
  IFS='&' read -ra PAIRS <<< "$QUERY"
  for pair in "${PAIRS[@]+"${PAIRS[@]}"}"; do
    [[ -z "$pair" ]] && continue
    key="${pair%%=*}"
    val="${pair#*=}"
    case "$key" in
      project) PROJECT_PATH="$(urldecode "$val")" ;;
      file)    FILE_WITH_POS="$(urldecode "$val")" ;;
    esac
  done
fi

FILE_PATH="$FILE_WITH_POS"
LINE=1
COL=1
if [[ "$FILE_WITH_POS" =~ ^(.*):([0-9]+):([0-9]+)$ ]]; then
  FILE_PATH="${BASH_REMATCH[1]}"
  LINE="${BASH_REMATCH[2]}"
  COL="${BASH_REMATCH[3]}"
elif [[ "$FILE_WITH_POS" =~ ^(.*):([0-9]+)$ ]]; then
  FILE_PATH="${BASH_REMATCH[1]}"
  LINE="${BASH_REMATCH[2]}"
fi

# Optional debug log:
# printf '%s | %s | %s:%s\n' "$PROJECT_PATH" "$FILE_PATH" "$LINE" "$COL" > /tmp/mindfs-open.log

# === Replace with your own open command ===
# Example:
# nohup code --goto "${FILE_PATH}:${LINE}:${COL}" >/dev/null 2>&1 &
if [[ -n "$FILE_PATH" ]]; then
  nohup xdg-open "$FILE_PATH" >/dev/null 2>&1 &
fi
EOF
  chmod +x "$HANDLER"
  echo "Created handler script: $HANDLER"
else
  chmod +x "$HANDLER"
  echo "Kept existing handler script: $HANDLER"
fi

cat <<EOF > "$DESKTOP_FILE"
[Desktop Entry]
Name=${DISPLAY_NAME}
Exec="${HANDLER}" %u
Type=Application
Terminal=false
NoDisplay=true
MimeType=x-scheme-handler/${SCHEME};
EOF

xdg-mime default "$DESKTOP_NAME" "x-scheme-handler/${SCHEME}"
if command -v update-desktop-database >/dev/null 2>&1; then
  update-desktop-database "$DESKTOP_DIR" >/dev/null 2>&1 || true
fi

echo "Registered ${SCHEME}:// -> $HANDLER"
echo "MindFS template example: ${SCHEME}://open?project={projectPath}&file={filePathWithLineCol}"
