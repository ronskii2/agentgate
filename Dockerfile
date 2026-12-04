# AgentGate OCI image built from source: static binary on distroless (SPEC §8.1).
# Release images are built by GoReleaser from Dockerfile.release instead.
FROM golang:1.26 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /out/agentgate ./cmd/agentgate \
 && mkdir -p /out/var/lib/agentgate /out/run/agentgate /out/etc/agentgate

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/agentgate /usr/bin/agentgate
COPY --from=build --chown=65532:65532 /out/var/lib/agentgate /var/lib/agentgate
COPY --from=build --chown=65532:65532 /out/run/agentgate /run/agentgate
COPY --from=build /out/etc/agentgate /etc/agentgate
ENV XDG_DATA_HOME=/var/lib/agentgate XDG_CONFIG_HOME=/var/lib/agentgate
VOLUME ["/var/lib/agentgate"]
EXPOSE 80 443 443/udp
USER 65532:65532
ENTRYPOINT ["/usr/bin/agentgate"]
CMD ["run", "--config", "/etc/agentgate/agentgate.yaml"]
