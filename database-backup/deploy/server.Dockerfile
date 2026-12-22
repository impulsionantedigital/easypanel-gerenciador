# Central (UI + API + agendador). Contexto de build: o diretório database-backup/.
# Estágios de build rodam na arquitetura do builder; o Go faz cross-compile (amd64/arm64).
FROM --platform=$BUILDPLATFORM node:22-slim AS web
WORKDIR /web
COPY server/web/package.json server/web/package-lock.json ./
RUN npm ci
COPY server/web/ ./
RUN npm run build

FROM --platform=$BUILDPLATFORM golang:1.27-bookworm AS build
ARG TARGETOS
ARG TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=web /web/dist/ server/web/dist/
# timetzdata embute o banco de fusos horários: TZ=America/Sao_Paulo resolve na imagem distroless.
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -tags timetzdata -ldflags "-s -w" -o /out/server ./cmd/server \
 && mkdir -p /data-empty

FROM gcr.io/distroless/static-debian12:nonroot
# /data precisa ser gravável pelo uid 65532 (nonroot); volumes novos herdam este dono.
COPY --from=build --chown=65532:65532 /data-empty /data
COPY --from=build /out/server /server
ENV DATA_DIR=/data
VOLUME /data
EXPOSE 8080
USER 65532:65532
ENTRYPOINT ["/server"]
