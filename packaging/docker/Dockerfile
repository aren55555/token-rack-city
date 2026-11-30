# SPDX-License-Identifier: AGPL-3.0-or-later
#
# trc-server's container image. GoReleaser builds trc-server and puts it at
# $TARGETPLATFORM/trc-server in the build context.
#
#   docker run --rm -v trc-data:/data ghcr.io/aren55555/trc-server \
#     init --data /data --name "My Board" --url https://board.example.com --disk-budget 200MB
#   docker run -d -v trc-data:/data -p 443:443 -p 7443:7443 ghcr.io/aren55555/trc-server

# An empty /data owned by the image's non-root user, so a new volume
# mounted there is writable. Runs on the build machine; nothing from it
# but the directory is kept.
FROM --platform=$BUILDPLATFORM busybox:stable AS data
RUN mkdir /data && chown 65532:65532 /data

# Distroless: CA certificates, time zones, a non-root user, no shell.
FROM gcr.io/distroless/static-debian12:nonroot
ARG TARGETPLATFORM
COPY --from=data --chown=65532:65532 /data /data
COPY $TARGETPLATFORM/trc-server /usr/bin/trc-server
USER nonroot
VOLUME /data
# Web UI (and Let's Encrypt), gRPC API, optional plain-HTTP redirect.
EXPOSE 443 7443 80
ENTRYPOINT ["/usr/bin/trc-server"]
CMD ["run", "--data", "/data"]
