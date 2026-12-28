# The images of a release. The context is what `scripts/release/docker-context.sh` puts in OUT: the very files of the
# release's archives, so both images hold the same program as an installation on a server of its own.
#   docker build -f deploy/docker/Dockerfile --target sellright OUT
FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5 AS sellright
ARG TARGETARCH
COPY --chown=65532:65532 data/ /var/lib/sellright/
COPY ${TARGETARCH}/engine/ /usr/local/bin/
WORKDIR /var/lib/sellright
VOLUME /var/lib/sellright
EXPOSE 3300
ENTRYPOINT ["sellright-engine"]
CMD ["worker"]

# Only for the one library that the storefront's Node needs and the base below lacks.
FROM node:26.15.1-trixie-slim@sha256:a74d637856659a6f5bb7e8e815a0c9c0be1901711ae0d0279c1e8a53e8d0c27e AS node

FROM gcr.io/distroless/cc-debian13:nonroot@sha256:147226966a55b5d45e282d5c504872f2b0abcc2ef2a3a7eba44f8e175f872bdd AS sellright-storefront
ARG TARGETARCH
COPY --from=node /usr/lib/*-linux-gnu/libatomic.so.1 /usr/lib/
COPY ${TARGETARCH}/web/storefront/ /app/
# Empty: a new volume takes its owner from here.
COPY --chown=65532:65532 data/state/ /var/lib/sellright-storefront/
ENV NODE_ENV=production HOST=0.0.0.0 PORT=4100 SELLRIGHT_KEPT_FILES=/var/lib/sellright-storefront
WORKDIR /app
EXPOSE 4100
ENTRYPOINT ["/app/node", "server/entry.express.js"]
