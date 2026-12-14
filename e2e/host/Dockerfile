FROM debian:13
RUN apt-get update \
 && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
    systemd docker.io docker-cli openssh-server openssh-client ansible-core \
    iptables ca-certificates curl jq socat \
 && apt-get clean
STOPSIGNAL SIGRTMIN+3
CMD ["/lib/systemd/systemd"]
