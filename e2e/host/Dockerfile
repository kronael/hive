FROM debian:13
RUN apt-get update \
 && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
    systemd docker.io docker-cli openssh-server openssh-client ansible-core \
    iptables iproute2 ca-certificates curl jq socat \
 && apt-get clean
RUN systemctl mask getty@.service getty.target console-getty.service systemd-modules-load.service
STOPSIGNAL SIGRTMIN+3
CMD ["/lib/systemd/systemd"]
