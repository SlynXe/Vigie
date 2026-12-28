#!/bin/sh
set -eu
cd "$(dirname "$0")"

say() {
  printf '%s\n' "$1" >&2
}

fail() {
  say "$1"
  exit 1
}

value() {
  if [ -f .env ]; then
    sed -n "s/^$1=//p" .env
  fi
}

tr_() {
  if [ "$lang" = en ]; then printf '%s' "$2"; else printf '%s' "$1"; fi
}

ask() {
  printf '%s ' "$1" >&2
  read -r answer || fail "$(tr_ "Installation interrompue." "Installation interrupted.")"
  printf '%s' "${answer:-$2}"
}

secret() {
  printf '%s ' "$1" >&2
  if [ -t 0 ]; then stty -echo; fi
  read -r answer || fail "$(tr_ "Installation interrompue." "Installation interrupted.")"
  if [ -t 0 ]; then
    stty echo
    printf '\n' >&2
  fi
  printf '%s' "${answer:-$2}"
}

confirm() {
  if [ "$2" = o ]; then keys=$(tr_ "[O/n]" "[Y/n]"); else keys=$(tr_ "[o/N]" "[y/N]"); fi
  while :; do
    reply=$(ask "$1 $keys" "$2") || exit 1
    case $reply in
      o | O | oui | Oui | y | Y | yes | Yes) return 0 ;;
      n | N | non | Non | no | No) return 1 ;;
    esac
    say "$(tr_ "Réponds o (oui) ou n (non)." "Answer y (yes) or n (no).")"
  done
}

one_or_two() {
  while :; do
    pick=$(ask "$(tr_ "Ton choix [$1] :" "Your choice [$1]:")" "$1") || exit 1
    case $pick in
      1 | 2)
        printf '%s' "$pick"
        return
        ;;
    esac
    say "$(tr_ "Réponds 1 ou 2." "Answer 1 or 2.")"
  done
}

private_address() {
  case $1 in
    "" | *[!0-9a-fA-F.:]*) return 1 ;;
    10.* | 127.* | 192.168.* | 172.1[6-9].* | 172.2[0-9].* | 172.3[01].*) return 0 ;;
    100.6[4-9].* | 100.[7-9][0-9].* | 100.1[01][0-9].* | 100.12[0-7].*) return 0 ;;
    f[cd]*:*) return 0 ;;
  esac
  return 1
}

follows() {
  case $(value COMPOSE_FILE) in
    *"$1"*) printf 'o' ;;
    *) printf 'n' ;;
  esac
}

docker_group() {
  stat -c %g /var/run/docker.sock
}

choose_language() {
  say "Language / Langue:"
  say "  1) English"
  say "  2) Français"
  current=1
  [ "$(value VIGIE_LANG)" != fr ] || current=2
  while :; do
    pick=$(ask "Your choice / Ton choix [$current]:" "$current") || exit 1
    case $pick in
      1) lang=en && return ;;
      2) lang=fr && return ;;
    esac
    say "Answer 1 or 2. / Réponds 1 ou 2."
  done
}

accept_terms() {
  say "$(tr_ "Vigie est un projet personnel, fourni « tel quel » :" "Vigie is a personal project, provided \"as is\":")"
  say "$(tr_ "  - sans aucune garantie et sans support ;" "  - with no warranty and no support;")"
  say "$(tr_ "  - à tes risques : l'auteur ne répond pas des dommages ou pertes liés à son usage ;" "  - at your own risk: the author is not liable for damage or loss caused by its use;")"
  say "$(tr_ "  - sous licence MIT (fichier LICENSE), avec les conditions du fichier CONDITIONS.md." "  - under the MIT licence (LICENSE file), with the terms in CONDITIONS.md.")"
  while :; do
    reply=$(ask "$(tr_ "Acceptes-tu la licence et ces conditions ? (o/n) :" "Do you accept the licence and these terms? (y/n):")" "") || exit 1
    case $reply in
      o | O | oui | Oui | y | Y | yes | Yes) return 0 ;;
      n | N | non | Non | no | No) fail "$(tr_ "Installation annulée : rien n'a été modifié." "Installation cancelled: nothing was changed.")" ;;
    esac
    say "$(tr_ "Réponds o (oui) ou n (non)." "Answer y (yes) or n (no).")"
  done
}

public_ipv4() {
  for found in $(hostname -I 2>/dev/null); do
    case $found in
      *:*) ;;
      *) private_address "$found" || printf '%s\n' "$found" ;;
    esac
  done | head -n 1
}

local_server() {
  host=${1#*://}
  host=${host%%/*}
  case $host in
    \[*) host=${host#\[} && host=${host%%\]*} ;;
    *) host=${host%%:*} ;;
  esac
  private_address "$host" && return 0
  case $host in
    *.localhost | *.local | *.lan | *.home | *.home.arpa | *.internal | *.ts.net) return 0 ;;
    *.*) return 1 ;;
  esac
  return 0
}

setup_vigie() {
  current=$(value VIGIE_PORT)
  current=${current:-8095}
  while :; do
    port=$(ask "$(tr_ "Port d'écoute [$current] :" "Listening port [$current]:")" "$current") || exit 1
    case $port in
      *[!0-9]*) ;;
      *) [ "$port" -ge 1 ] && [ "$port" -le 65535 ] && break ;;
    esac
    say "$(tr_ "Le port est un nombre entre 1 et 65535." "The port is a number between 1 and 65535.")"
  done
  settings="VIGIE_PORT=$port"
  exposed=$(public_ipv4)
  current=$(value VIGIE_ADDRESS)
  if [ -n "$exposed" ] || [ -n "$current" ]; then
    [ -z "$exposed" ] || say "$(tr_ "Cette machine a une adresse publique ($exposed) : Vigie peut n'écouter que sur ton VPN ou ton réseau privé." "This machine has a public address ($exposed): Vigie can listen on your VPN or private network only.")"
    [ -n "$current" ] || current=$(tailscale ip -4 2>/dev/null | head -n 1 || true)
    while :; do
      address=$(ask "$(tr_ "Adresse d'écoute (0.0.0.0 pour toutes, internet compris) [$current] :" "Listening address (0.0.0.0 for all, internet included) [$current]:")" "$current") || exit 1
      [ "$address" = 0.0.0.0 ] && break
      private_address "$address" && break
      say "$(tr_ "Il faut une adresse privée ou de VPN, ou 0.0.0.0." "A private or VPN address is required, or 0.0.0.0.")"
    done
    settings="$settings
VIGIE_ADDRESS=$address"
  fi
  files=compose.yaml
  say "$(tr_ "Vigie peut aussi répondre en HTTPS sur un second port, avec un certificat auto-signé (le navigateur affiche un avertissement la première fois)." "Vigie can also answer over HTTPS on a second port, with a self-signed certificate (the browser warns the first time).")"
  if confirm "$(tr_ "Activer le HTTPS ?" "Enable HTTPS?")" "$(follows compose.https.yaml)"; then
    current=$(value VIGIE_HTTPS_PORT)
    current=${current:-8444}
    while :; do
      secure=$(ask "$(tr_ "Port HTTPS [$current] :" "HTTPS port [$current]:")" "$current") || exit 1
      case $secure in
        *[!0-9]*) ;;
        *) [ "$secure" -ge 1 ] && [ "$secure" -le 65535 ] && [ "$secure" != "$port" ] && break ;;
      esac
      say "$(tr_ "Le port est un nombre entre 1 et 65535, différent du premier." "The port is a number between 1 and 65535, different from the first one.")"
    done
    files="$files:compose.https.yaml"
    settings="$settings
VIGIE_HTTPS_PORT=$secure"
  fi
  if [ -z "$(value VIGIE_KEY)" ]; then
    settings="$settings
VIGIE_KEY=$(head -c 32 /dev/urandom | base64 | tr -d '\n')"
  fi
  say "$(tr_ "Voir tes conteneurs Docker demande le socket Docker, qui donne le contrôle complet de la machine. Il n'est confié qu'à un second conteneur sans réseau." "Seeing your Docker containers needs the Docker socket, which gives full control of the machine. It is only given to a second container with no network.")"
  if confirm "$(tr_ "L'activer ?" "Enable it?")" "$(follows compose.docker.yaml)"; then
    files="$files:compose.docker.yaml"
    settings="$settings
DOCKER_GID=$(docker_group)"
  fi
  say "$(tr_ "Mettre Vigie à jour depuis le site demande aussi le socket Docker, confié à un petit service qui ne sait qu'installer la dernière version publiée. Ce dossier doit venir de git clone." "Updating Vigie from the web page also needs the Docker socket, given to a small service that can only install the latest published version. This folder must come from git clone.")"
  if confirm "$(tr_ "Activer le bouton de mise à jour ?" "Enable the update button?")" "$(follows compose.update.yaml)"; then
    case $files in
      *compose.docker.yaml*) ;;
      *)
        settings="$settings
DOCKER_GID=$(docker_group)"
        ;;
    esac
    files="$files:compose.update.yaml"
    settings="$settings
VIGIE_DIR=$(pwd)
VIGIE_OWNER=$(stat -c %u:%g .)"
  fi
  if [ "$files" != compose.yaml ]; then
    settings="$settings
COMPOSE_FILE=$files"
  fi
}

setup_agent() {
  say ""
  say "$(tr_ "Dans Vigie, va d'abord dans Réglages > Systèmes > Ajouter un système : il affiche un jeton." "In Vigie, first go to Settings > Systems > Add a system: it shows a token.")"
  say ""
  say "$(tr_ "Comment les mesures arrivent-elles à Vigie ? (le même choix que dans Vigie)" "How do the metrics reach Vigie? (same choice as in Vigie)")"
  say "$(tr_ "  1) Cette machine les envoie à Vigie" "  1) This machine sends them to Vigie")"
  say "$(tr_ "  2) Vigie vient les chercher (cette machine ne peut pas joindre Vigie)" "  2) Vigie fetches them (this machine cannot reach Vigie)")"
  current=1
  [ -z "$(value VIGIE_BIND)" ] || current=2
  mode=$(one_or_two "$current") || exit 1
  if [ "$mode" = 1 ]; then
    current=$(value VIGIE_SERVER)
    while :; do
      server=$(ask "$(tr_ "Adresse de Vigie (exemple : http://192.168.1.10:8095) [$current] :" "Vigie's address (example: http://192.168.1.10:8095) [$current]:")" "$current") || exit 1
      case $server in
        https://?*) break ;;
        http://?*)
          local_server "$server" && break
          say "$(tr_ "En http sur internet, le jeton circule en clair." "Over http on the internet, the token travels unencrypted.")"
          confirm "$(tr_ "Continuer quand même ?" "Continue anyway?")" n && break
          continue
          ;;
      esac
      say "$(tr_ "L'adresse doit commencer par http:// ou https://" "The address must start with http:// or https://")"
    done
    files=compose.agent.yaml
    settings="VIGIE_SERVER=$server"
  else
    current=$(value VIGIE_BIND)
    [ -n "$current" ] || current=$(tailscale ip -4 2>/dev/null | head -n 1 || true)
    while :; do
      bind=$(ask "$(tr_ "Adresse de cette machine sur ton VPN ou ton réseau privé [$current] :" "This machine's address on your VPN or private network [$current]:")" "$current") || exit 1
      private_address "$bind" && break
      say "$(tr_ "Il faut une adresse privée ou de VPN, jamais une adresse publique." "A private or VPN address is required, never a public one.")"
    done
    files=compose.agent-pull.yaml
    settings="VIGIE_BIND=$bind"
  fi
  current=$(value VIGIE_TOKEN)
  hint=$(tr_ "il ne s'affiche pas" "it stays hidden")
  [ -z "$current" ] || hint=$(tr_ "Entrée pour garder l'actuel" "Enter to keep the current one")
  while :; do
    token=$(secret "$(tr_ "Colle le jeton donné par Vigie ($hint) :" "Paste the token given by Vigie ($hint):")" "$current") || exit 1
    [ "${#token}" -ge 20 ] && break
    say "$(tr_ "Jeton manquant ou incomplet : copie-le en entier." "Missing or incomplete token: copy all of it.")"
  done
  say "$(tr_ "Suivre aussi les conteneurs Docker de cette machine demande le socket Docker, qui donne le contrôle complet de la machine. Il n'est confié qu'à un second conteneur sans réseau." "Following this machine's Docker containers needs the Docker socket, which gives full control of the machine. It is only given to a second container with no network.")"
  if confirm "$(tr_ "Les suivre ?" "Follow them?")" "$(follows compose.agent-docker.yaml)"; then
    files="$files:compose.agent-docker.yaml"
    settings="$settings
DOCKER_GID=$(docker_group)"
  fi
  settings="$settings
VIGIE_TOKEN=$token
COMPOSE_FILE=$files"
}

[ "$(uname -s)" = "Linux" ] || fail "Vigie s'installe sur une machine Linux. / Vigie installs on a Linux machine."
command -v docker >/dev/null 2>&1 || fail "Docker n'est pas installé / Docker is not installed: https://docs.docker.com/engine/install/"
docker compose version >/dev/null 2>&1 || fail "Il manque Docker Compose / Docker Compose is missing (docker-compose-plugin, docker-compose-v2)."
docker info >/dev/null 2>&1 || fail "Docker ne répond pas : relance avec sudo. / Docker does not answer: run again with sudo."

trap 'if [ -t 0 ]; then stty echo; fi' EXIT
trap 'exit 130' INT TERM

lang=en
choose_language
accept_terms

previous=""
if [ -f .env ]; then
  previous=1
  [ -z "$(value VIGIE_TOKEN)" ] || previous=2
  say "$(tr_ "Appuie sur Entrée pour garder ta réponse précédente." "Press Enter to keep your previous answer.")"
fi

say "$(tr_ "Que veux-tu installer sur cette machine ?" "What do you want to install on this machine?")"
say "$(tr_ "  1) Vigie : le tableau de bord (sur une seule machine)" "  1) Vigie: the dashboard (on one machine only)")"
say "$(tr_ "  2) Un agent : pour voir cette machine dans une Vigie déjà installée ailleurs" "  2) An agent: to see this machine in a Vigie installed elsewhere")"
role=$(one_or_two "${previous:-1}") || exit 1

if [ "$role" = 1 ]; then
  setup_vigie
else
  setup_agent
fi

if [ -n "$previous" ] && [ "$previous" != "$role" ]; then
  say "$(tr_ "Cette machine avait l'autre installation. Ses données sont conservées." "This machine had the other installation. Its data is kept.")"
  if confirm "$(tr_ "L'arrêter ?" "Stop it?")" o; then
    docker compose down
  fi
fi

kept=""
if [ -f .env ]; then
  kept=$(grep -vE '^(VIGIE_LANG|VIGIE_PORT|VIGIE_ADDRESS|VIGIE_HTTPS_PORT|VIGIE_DIR|VIGIE_OWNER|DOCKER_GID|COMPOSE_FILE|VIGIE_SERVER|VIGIE_BIND|VIGIE_TOKEN)=' .env || true)
fi
(
  umask 077
  {
    printf 'VIGIE_LANG=%s\n' "$lang"
    printf '%s\n' "$settings"
    [ -z "$kept" ] || printf '%s\n' "$kept"
  } >.env
  chmod 600 .env
  [ "$(id -u)" != 0 ] || chown "$(stat -c %u:%g .)" .env
)

if [ -n "${VIGIE_IMAGE:-$(value VIGIE_IMAGE)}" ]; then
  docker compose pull
else
  docker compose build --pull
fi
if [ "$role" = 2 ]; then
  docker compose up -d --no-build --remove-orphans --force-recreate
else
  docker compose up -d --no-build --remove-orphans
fi

if [ "$role" = 2 ]; then
  bind=$(value VIGIE_BIND)
  if [ -n "$bind" ]; then
    printf '\n%s %s:8096. %s\n' "$(tr_ "Agent lancé : il attend Vigie sur" "Agent started: waiting for Vigie on")" "$bind" "$(tr_ "Dans Vigie, la machine passe « en ligne » en quelques secondes." "In Vigie, the machine turns online within seconds.")"
    exit 0
  fi
  printf '\n%s\n' "$(tr_ "Agent lancé, vérification de la liaison..." "Agent started, checking the connection...")"
  sleep 20
  problem=$(docker compose logs agent 2>/dev/null | grep -oE '(envoi impossible|cannot send).*' | tail -n 1 || true)
  if [ -n "$problem" ]; then
    fail "$(tr_ "L'agent n'arrive pas à joindre Vigie ($problem). Relance ce script pour corriger l'adresse ou le jeton." "The agent cannot reach Vigie ($problem). Run this script again to fix the address or the token.")"
  fi
  tr_ "La liaison fonctionne : la machine apparaît sur l'accueil de Vigie." "Connected: the machine now appears on Vigie's home page."
  echo
  exit 0
fi

port=$(value VIGIE_PORT)
address=$(value VIGIE_ADDRESS)
case $address in
  "" | 0.0.0.0) address=$(hostname -I 2>/dev/null | awk '{print $1}') ;;
esac
printf '\n%s http://%s:%s\n' "$(tr_ "Vigie est lancée :" "Vigie is running:")" "${address:-$(tr_ adresse-de-cette-machine this-machine-address)}" "${port:-8095}"
case $(value COMPOSE_FILE) in
  *compose.https.yaml*) printf '%s https://%s:%s\n' "$(tr_ "En HTTPS :" "Over HTTPS:")" "${address:-$(tr_ adresse-de-cette-machine this-machine-address)}" "$(value VIGIE_HTTPS_PORT)" ;;
esac

tries=0
while [ "$tries" -lt 15 ]; do
  code=$(docker compose logs vigie 2>/dev/null | grep -o 'code [A-Z0-9]\{4\}-[A-Z0-9]\{4\}' | tail -n 1 || true)
  if [ -n "$code" ]; then
    printf '%s %s\n' "$(tr_ "Pour créer ton compte, saisis le" "To create your account, enter the")" "$code"
    exit 0
  fi
  docker compose logs vigie 2>/dev/null | grep -qE 'Vigie (écoute|is listening)' && exit 0
  tries=$((tries + 1))
  sleep 1
done
