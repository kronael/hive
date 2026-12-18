#!/bin/sh
set -eu

: "${HIVE_DOMAIN:?HIVE_DOMAIN is not set or is empty}"
: "${HIVE_JWKS_URL:?HIVE_JWKS_URL is not set or is empty}"
HIVE_TLS_ISSUER=${HIVE_TLS_ISSUER:-}

here=$(cd "$(dirname "$0")" && pwd)
binary=$here/../dist/hive
runsc_args='"--overlay2=root:memory,size=64m"'
restart=

die() {
	echo "hive-install: $*" >&2
	exit 1
}

note() {
	echo "changed: $*"
}

queue() {
	case " $restart " in
	*" $1 "*) ;;
	*) restart="$restart $1" ;;
	esac
}

ensure_attrs() {
	if [ "$(stat -c %U:%a "$1")" != "$2:$3" ]; then
		chown "$2" "$1"
		chmod "$3" "$1"
		note "$1"
	fi
}

ensure_dir() {
	if [ ! -d "$1" ]; then
		install -d -o "$2" -m "$3" "$1"
		note "$1"
		return 1
	fi
	if [ "$(stat -c %U:%a "$1")" != "$2:$3" ]; then
		ensure_attrs "$1" "$2" "$3"
		return 1
	fi
}

ensure_file() {
	if ! cmp -s "$1" "$2"; then
		install -o root -g root -m "$3" "$1" "$2"
		note "$2"
		return 1
	fi
	ensure_attrs "$2" root "$3"
}

[ "$(id -u)" -eq 0 ] || die "run as root"

published=
for box in hivebox-proxy hivebox-registry; do
	if inspected=$(docker container inspect --format \
		'{{index .Config.Labels "hive.box"}}{{"\n"}}{{range .NetworkSettings.Ports}}{{range .}}{{println .HostIp .HostPort}}{{end}}{{end}}' \
		"$box" 2>/dev/null); then
		label=$(printf '%s\n' "$inspected" | head -n 1)
		if [ "$label" != 1 ] &&
			[ "$(systemctl is-active "$box" || true)" != active ]; then
			die "a container named $box exists without the label hive.box=1 and its unit is not active; the unit removes that name on start, so rename or remove the container first"
		fi
		published="$published
$(printf '%s\n' "$inspected" | tail -n +2 | grep ' ' |
			sed -e 's/^\([^ ]*:[^ ]*\) \(.*\)$/[\1]:\2/' \
				-e 's/^\([^ :]*\) \(.*\)$/\1:\2/' || true)"
	fi
done

listeners=$(ss -H -l -t -n -p '( sport = :80 or sport = :443 or sport = :5000 )')
foreign=$(printf '%s\n' "$listeners" | awk -v published="$published" '
	BEGIN {
		n = split(published, lines, "\n")
		for (i = 1; i <= n; i++) {
			owned[lines[i]] = 1
		}
	}
	NF && !(($4 in owned) && /"docker-proxy"/) {
		printf "%s%s", sep, $0
		sep = "; "
	}')
[ -z "$foreign" ] || die "another process listens on port 80, 443 or 5000, which the hivebox-proxy and hivebox-registry containers publish (nginx? another container?); hive and the nginx role are exclusive on one host: $foreign"

[ -f "$binary" ] || die "$binary is missing; run make build in the hive checkout"

runtimes=$(docker info --format '{{json .Runtimes}}')
runsc=$(printf '%s\n' "$runtimes" | sed -n 's/.*"runsc":{\([^}]*\)}.*/\1/p')
printf '%s\n' "$runsc" | grep -qF "$runsc_args" ||
	die "docker has no runsc runtime with --overlay2=root:memory,size=64m; set gvisor_channel and runsc_args in common"

if ! command -v nft >/dev/null 2>&1; then
	apt-get update -qq
	DEBIAN_FRONTEND=noninteractive apt-get install -y -qq nftables
	note nftables
fi

if ! id hive >/dev/null 2>&1; then
	useradd --system --create-home --gid docker --shell /bin/sh -p '*' hive
	note "user hive"
fi

ensure_dir /etc/hive root 755 || true
ensure_dir /srv/key/hive hive 700 || true
ensure_dir /srv/run/hive hive 755 || queue hivebox-proxy
ensure_dir /srv/data/hive root 755 || true
ensure_dir /srv/data/hive/registry root 700 || true
ensure_dir /srv/data/hive/caddy root 755 || true

ca=/srv/key/hive/ssh_ca
if [ ! -e "$ca" ]; then
	ssh-keygen -q -t ed25519 -N '' -C hive-ssh-ca -f "$ca"
	note "$ca"
fi
ca_public=$(ssh-keygen -y -f "$ca")
if [ ! -e "$ca.pub" ]; then
	printf '%s\n' "$ca_public" >"$ca.pub"
	note "$ca.pub"
fi
want=$(printf '%s\n' "$ca_public" | awk '{print $1, $2}')
have=$(awk '{print $1, $2}' "$ca.pub")
[ "$want" = "$have" ] ||
	die "$ca.pub does not match $ca; restore the pair, or remove both to issue a new CA"
chown hive "$ca" "$ca.pub"
ensure_attrs "$ca" hive 600
ensure_attrs "$ca.pub" hive 644

secret=/etc/hive/registry.env
if [ ! -e "$secret" ]; then
	value=$(head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n')
	[ "${#value}" -eq 64 ] || die "registry secret is not 64 hex characters"
	(
		umask 077
		printf 'REGISTRY_HTTP_SECRET=%s\n' "$value" >"$secret.new"
		mv "$secret.new" "$secret"
	)
	note "$secret"
fi
ensure_attrs "$secret" root 600

for network in hive hivebox; do
	if bridge=$(docker network inspect --format \
		'{{index .Options "com.docker.network.bridge.name"}}' "$network" \
		2>/dev/null); then
		[ "$bridge" = "$network" ] ||
			die "the $network network exists without com.docker.network.bridge.name=$network; remove it and rerun, or the firewall rules miss its bridge"
	else
		docker network create \
			-o "com.docker.network.bridge.name=$network" "$network" >/dev/null
		note "network $network"
	fi
done

ensure_file "$binary" /usr/local/bin/hive 755 || queue hive
ensure_file "$here/Caddyfile" /etc/hive/Caddyfile 644 || queue hivebox-proxy
ensure_file "$here/hive.nft" /etc/hive/hive.nft 644 || queue hive-firewall
for unit in hive-firewall hive hivebox-proxy hivebox-registry; do
	ensure_file "$here/$unit.service" "/etc/systemd/system/$unit.service" 644 ||
		queue "$unit"
done
ensure_file "$here/resolv.conf" /etc/hive/resolv.conf 644 || true

reload_sshd=false
ensure_file "$here/sshd_hive.conf" /etc/ssh/sshd_config.d/hive.conf 644 ||
	reload_sshd=true

env_file=$(mktemp)
trap 'rm -f -- "$env_file"' EXIT
{
	echo "HIVE_DOMAIN=$HIVE_DOMAIN"
	echo "HIVE_JWKS_URL=$HIVE_JWKS_URL"
	[ -z "$HIVE_TLS_ISSUER" ] || echo "HIVE_TLS_ISSUER=$HIVE_TLS_ISSUER"
} >"$env_file"
if ! ensure_file "$env_file" /etc/hive/hive.env 644; then
	queue hive
	queue hivebox-proxy
fi

systemctl daemon-reload

case "$restart " in
*" hive-firewall "*) systemctl restart hive-firewall ;;
*) for unit in $restart; do systemctl restart "$unit"; done ;;
esac
if $reload_sshd; then
	systemctl reload sshd
fi

sshd_settings=$(/usr/sbin/sshd -T -C user=hive,host=localhost,addr=127.0.0.1)
printf '%s\n' "$sshd_settings" | grep -Eq '^allowusers[[:space:]](.*[[:space:]])?hive([[:space:]].*)?$' ||
	die "sshd -T for user hive prints no allowusers line naming hive; add hive to allowed_users"
printf '%s\n' "$sshd_settings" | grep -qFx 'trustedusercakeys /srv/key/hive/ssh_ca.pub' ||
	die "sshd -T for user hive does not print trustedusercakeys /srv/key/hive/ssh_ca.pub; common's sshd_config must Include sshd_config.d"

for unit in hive-firewall hivebox-registry hivebox-proxy hive; do
	if ! systemctl is-enabled -q "$unit" || ! systemctl is-active -q "$unit"; then
		systemctl enable --now "$unit"
		note "unit $unit"
	fi
done
