# The images of a release. The context is what `scripts/release/build.sh pack` puts in OUT.docker: the very files of the
# release's archives, so both images hold the same program as an installation on a server of its own.
#   docker build -f deploy/docker/Dockerfile --target sellright OUT.docker
FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5 AS sellright
ARG TARGETARCH
COPY --chown=65532:65532 data/ /var/lib/sellright/
COPY ${TARGETARCH}/engine/ /usr/local/bin/
WORKDIR /var/lib/sellright
VOLUME /var/lib/sellright
EXPOSE 3300
ENTRYPOINT ["sellright-engine"]
CMD ["worker"]

FROM gcr.io/distroless/cc-debian13:nonroot@sha256:147226966a55b5d45e282d5c504872f2b0abcc2ef2a3a7eba44f8e175f872bdd AS sellright-storefront
ARG TARGETARCH
COPY ${TARGETARCH}/web/storefront/ /app/
ENV NODE_ENV=production HOST=0.0.0.0 PORT=4100
WORKDIR /app
EXPOSE 4100
ENTRYPOINT ["/app/node", "server/entry.express.js"]
