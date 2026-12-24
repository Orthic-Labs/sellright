# A freshly installed server, as far as the installer can tell: systemd runs, and nothing but the base system is there. The
# extra packages are the rehearsal's own.
ARG SYSTEM
FROM ${SYSTEM}
RUN apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends systemd systemd-sysv dbus curl ca-certificates python3 openssl rclone jq iproute2 >/dev/null \
 && rm -f /lib/systemd/system/multi-user.target.wants/getty* /etc/machine-id && touch /etc/machine-id
STOPSIGNAL SIGRTMIN+3
CMD ["/sbin/init"]
