ARG RUNISLE_GO_IMAGE=golang:1.26.8-alpine3.24@sha256:8ac98ca534ac3f51e1f420a1dd2c15e74c75cfa0f23f3ad27eb5d7236c349a0c
ARG RUNISLE_NODE_IMAGE=node:24.18.0-alpine3.24@sha256:a0b9bf06e4e6193cf7a0f58816cc935ff8c2a908f81e6f1a95432d679c54fbfd
ARG RUNISLE_BASE_IMAGE=alpine:3.24@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf

FROM $RUNISLE_GO_IMAGE AS go-build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ cmd/
COPY contracts/ contracts/
COPY internal/ internal/
RUN CGO_ENABLED=0 go build -buildvcs=false -trimpath -o /out/runisle ./cmd/runisle

FROM $RUNISLE_NODE_IMAGE AS web-build
ARG RUNISLE_PNPM_VERSION=11.25.0
WORKDIR /src
COPY frontend/package.json frontend/pnpm-lock.yaml ./
RUN npm install --global "pnpm@$RUNISLE_PNPM_VERSION" && pnpm install --frozen-lockfile
COPY frontend/ ./
RUN pnpm build

FROM $RUNISLE_BASE_IMAGE
COPY --from=go-build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=go-build /out/runisle /usr/local/bin/runisle
COPY --from=web-build /src/dist/ /usr/share/runisle/console/
COPY frontend/LICENSE.shadcn.md frontend/LICENSE.xterm.txt frontend/LICENSE.xterm-addon-fit.txt frontend/NOTICE.md /usr/share/doc/runisle/
USER 10001:10001
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/runisle"]
CMD ["serve"]
