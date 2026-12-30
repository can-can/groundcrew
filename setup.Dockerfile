# The setup image: all that an installation needs and that is not a service. It
# has the install and update code, the compose files, the addresses of the other
# images, and Docker. install/start.sh is its program (gc-setup).
#
#   On a host:         the command groundcrew starts it with the Docker socket.
#   As one container:  it starts a Docker engine of its own.
#
# Build: sh scripts/release.sh VERSION. The folder tree/ comes from that script.

# docker:29-dind
FROM docker:29-dind@sha256:ff6bd2b68a433ad63bb88db1db2087d0e6d1a5a913b3ca42dfe3cb3bd6475881 AS engine
RUN apk add --no-cache curl jq && rm -rf /certs

# The image docker:dind makes a volume with no name for its data at each start. With
# only its files, there is none. gc-setup tells it when /data is not a volume.
FROM scratch
LABEL groundcrew.image=setup
COPY --from=engine / /
COPY tree/ /opt/groundcrew/
COPY install/start.sh /usr/local/bin/gc-setup
RUN chmod 0755 /usr/local/bin/gc-setup \
 && printf '%s\n' '#!/bin/sh' 'exec gc-setup command "$@"' > /usr/local/bin/groundcrew \
 && chmod 0755 /usr/local/bin/groundcrew
ENV PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
WORKDIR /
ENTRYPOINT ["docker-init", "--", "gc-setup"]
