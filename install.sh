#!/bin/sh
# Instala ou atualiza o comms-hub no Linux: o binário em ~/.local/bin/comms e um serviço systemd do
# usuário que só ouve em 127.0.0.1:4420. Nunca toca nos dados nem num serviço que já exista.
set -eu

REPO=https://github.com/byjuliocesa/comms-hub
BIN="$HOME/.local/bin"
UNIT="$HOME/.config/systemd/user/comms-hub.service"

die() {
  echo "comms-hub: $*" >&2
  exit 1
}

# Numa função, para que um download cortado no meio não execute nada.
main() {
  [ "$(uname -s)" = Linux ] || die "este instalador é para Linux"
  [ "$(uname -m)" = x86_64 ] || die "as releases são para x86_64, e esta máquina é $(uname -m)"
  for c in curl tar gzip sha256sum systemctl; do
    command -v "$c" >/dev/null || die "falta o comando $c"
  done

  # releases/latest redireciona para a página da release, cujo nome é a tag.
  tag=$(curl -fsSLI -o /dev/null -w '%{url_effective}' "$REPO/releases/latest")
  tag=${tag##*/}
  case $tag in v[0-9]*) ;; *) die "não achei a última release" ;; esac
  name="comms-hub-$tag-linux-amd64"

  mkdir -p "$BIN"
  # Ao lado do binário, para que o mv final seja atômico.
  tmp=$(mktemp -d "$BIN/.comms-install-XXXXXX")
  trap 'rm -rf "$tmp"' EXIT
  trap 'exit 1' HUP INT TERM

  echo "Baixando o comms-hub $tag"
  curl -fsSL -o "$tmp/$name.tar.gz" "$REPO/releases/download/$tag/$name.tar.gz"
  curl -fsSL -o "$tmp/$name.tar.gz.sha256" "$REPO/releases/download/$tag/$name.tar.gz.sha256"
  (cd "$tmp" && sha256sum -c "$name.tar.gz.sha256" >/dev/null) || die "o sha256 do download não confere"
  tar -xzf "$tmp/$name.tar.gz" -C "$tmp" "$name/comms"
  chmod 755 "$tmp/$name/comms"
  mv -f "$tmp/$name/comms" "$BIN/comms"
  echo "Instalado em $BIN/comms"

  new=
  if [ ! -e "$UNIT" ]; then
    new=1
    mkdir -p "$(dirname "$UNIT")"
    cat >"$UNIT" <<'UNIT_FILE'
[Unit]
Description=comms-hub (hub pessoal de comunicação)
After=network-online.target

[Service]
ExecStart=%h/.local/bin/comms serve --listen 127.0.0.1:4420
Restart=always
RestartSec=5

[Install]
WantedBy=default.target
UNIT_FILE
  fi

  systemctl --user daemon-reload 2>/dev/null || die "sem sessão systemd do usuário: entre direto como $(id -un), sem su nem sudo, e rode: systemctl --user enable --now comms-hub"
  if [ -n "$new" ]; then
    systemctl --user enable --now comms-hub
  elif systemctl --user is-active --quiet comms-hub; then
    # A fila fica no banco, e o WhatsApp entrega depois o que chegar durante o reinício.
    systemctl --user restart comms-hub
  else
    # Quem parou o serviço pode ter levado o número para outra máquina.
    echo "O serviço estava parado e continua assim. Para ligar: systemctl --user enable --now comms-hub"
    return
  fi

  addr=$(sed -n 's/^ExecStart=.*--listen[ =]\([^ ]*\).*/\1/p' "$UNIT")
  addr=${addr:-127.0.0.1:4420}
  tries=0
  until curl -fsS -o /dev/null "http://$addr/v1/health" 2>/dev/null; do
    tries=$((tries + 1))
    [ "$tries" -lt 40 ] || die "o hub não subiu. Veja o motivo com: journalctl --user -u comms-hub"
    sleep 0.5
  done
  echo "comms-hub $tag rodando em http://$addr"
  if [ -n "$new" ]; then
    echo "Para ligar um número: $BIN/comms owner <número> e depois $BIN/comms account add <conta>"
  fi
  if [ "$(loginctl show-user "$(id -un)" -p Linger --value 2>/dev/null)" != yes ]; then
    echo "Para continuar rodando depois que você sair: loginctl enable-linger"
  fi
}

main
