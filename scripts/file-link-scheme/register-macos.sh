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
Usage: register-macos.sh [--scheme <name>] [--display-name <label>] [--uninstall]

Registers (or unregisters) a silent macOS URL scheme handler using a lightweight
AppleScript .app bundle that forwards incoming URLs to ~/.local/bin/<scheme>.sh.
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

SAFE_ID="${SCHEME//[^a-zA-Z0-9.-]/-}"
APP_DIR="$HOME/Applications/MindFS-${SAFE_ID}.app"
HANDLER="$HOME/.local/bin/${SCHEME}.sh"
LSREGISTER="/System/Library/Frameworks/CoreServices.framework/Frameworks/LaunchServices.framework/Support/lsregister"

if [[ "$UNINSTALL" -eq 1 ]]; then
  if [[ -d "$APP_DIR" ]]; then
    "$LSREGISTER" -u "$APP_DIR" >/dev/null 2>&1 || true
    rm -rf "$APP_DIR"
    echo "Removed app bundle: $APP_DIR"
  else
    echo "App bundle not found: $APP_DIR"
  fi
  echo "Handler script left intact (remove manually if desired): $HANDLER"
  exit 0
fi

mkdir -p "$HOME/Applications" "$HOME/.local/bin"

if [[ ! -f "$HANDLER" ]]; then
  cat <<'EOF' > "$HANDLER"
#!/usr/bin/env bash
set -euo pipefail

RAW_URL="${1:-}"
[[ -z "$RAW_URL" ]] && exit 0

urldecode() {
  perl -e 'my $s = $ARGV[0]; $s =~ s/%([0-9A-Fa-f]{2})/chr(hex($1))/eg; print $s' "$1"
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
# export PATH="/usr/local/bin:/opt/homebrew/bin:$PATH"
# nohup code --goto "${FILE_PATH}:${LINE}:${COL}" >/dev/null 2>&1 &
if [[ -n "$FILE_PATH" ]]; then
  open -t "$FILE_PATH" >/dev/null 2>&1 &
fi
EOF
  chmod +x "$HANDLER"
  echo "Created handler script: $HANDLER"
else
  chmod +x "$HANDLER"
  echo "Kept existing handler script: $HANDLER"
fi

# macOS delivers URL schemes via Apple Events (GURL), so compile a small
# AppleScript .app bundle that runs the shell handler silently in the background.
rm -rf "$APP_DIR"
osacompile -o "$APP_DIR" -e "
on open location this_URL
  do shell script (quoted form of \"$HANDLER\") & \" \" & (quoted form of this_URL) & \" >/dev/null 2>&1 &\"
end open location
"

PLIST="$APP_DIR/Contents/Info.plist"
/usr/libexec/PlistBuddy -c "Add :CFBundleIdentifier string com.mindfs.scheme.${SAFE_ID}" "$PLIST" 2>/dev/null \
  || /usr/libexec/PlistBuddy -c "Set :CFBundleIdentifier com.mindfs.scheme.${SAFE_ID}" "$PLIST"
/usr/libexec/PlistBuddy -c "Add :CFBundleDisplayName string ${DISPLAY_NAME}" "$PLIST" 2>/dev/null \
  || /usr/libexec/PlistBuddy -c "Set :CFBundleDisplayName ${DISPLAY_NAME}" "$PLIST"
/usr/libexec/PlistBuddy -c "Add :CFBundleName string ${DISPLAY_NAME}" "$PLIST" 2>/dev/null \
  || /usr/libexec/PlistBuddy -c "Set :CFBundleName ${DISPLAY_NAME}" "$PLIST"
/usr/libexec/PlistBuddy -c "Add :LSUIElement bool true" "$PLIST" 2>/dev/null \
  || /usr/libexec/PlistBuddy -c "Set :LSUIElement true" "$PLIST"
/usr/libexec/PlistBuddy -c "Delete :CFBundleURLTypes" "$PLIST" 2>/dev/null || true
/usr/libexec/PlistBuddy -c "Add :CFBundleURLTypes array" "$PLIST"
/usr/libexec/PlistBuddy -c "Add :CFBundleURLTypes:0 dict" "$PLIST"
/usr/libexec/PlistBuddy -c "Add :CFBundleURLTypes:0:CFBundleURLName string ${DISPLAY_NAME}" "$PLIST"
/usr/libexec/PlistBuddy -c "Add :CFBundleURLTypes:0:CFBundleURLSchemes array" "$PLIST"
/usr/libexec/PlistBuddy -c "Add :CFBundleURLTypes:0:CFBundleURLSchemes:0 string ${SCHEME}" "$PLIST"

"$LSREGISTER" -f "$APP_DIR"

echo "Registered ${SCHEME}:// -> $HANDLER"
echo "MindFS template example: ${SCHEME}://open?project={projectPath}&file={filePathWithLineCol}"
