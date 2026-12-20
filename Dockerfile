# GoLLM-API en Docker: binario estático (CGO_ENABLED=0, SQLite
# embebido) sobre Alpine. Sin APP_URL definida la app escucha en
# 0.0.0.0:8099 y acepta cualquier Host (IP, localhost o dominio);
# con APP_URL definida, TrustHosts solo acepta ese host.
#
#   docker compose up -d --build
#   docker compose run --rm gollm-api ./gollm-api gollm:create-admin --username admin --password <contraseña>
#
# APP_KEY y ENCRYPTION_KEY: definirlas en el entorno (ver
# docker-compose.yml) es lo recomendado en producción. Si no
# vienen, el entrypoint genera unas y las guarda en el volumen
# storage, para que el primer arranque funcione sin pasos
# previos; ese volumen pasa a contener las claves, respaldarlo
# como tal. Perder ENCRYPTION_KEY deja las claves de proveedor
# guardadas indescifrables.

FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
ARG VERSION=dev
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X app/internal/version.Version=${VERSION}" -o /out/gollm-api .

FROM alpine:3.22
RUN apk add --no-cache ca-certificates tzdata \
    && addgroup -S -g 10001 gollm \
    && adduser -S -u 10001 -G gollm gollm
WORKDIR /app
COPY --from=build /out/gollm-api ./gollm-api
# Ranking global editable: se lee junto al binario/directorio
# de trabajo en tiempo de ejecución, no va embebido.
COPY ranking-modelos.txt ./ranking-modelos.txt
COPY docker-entrypoint.sh ./docker-entrypoint.sh
RUN chmod +x ./docker-entrypoint.sh \
    && mkdir -p storage \
    && chown -R gollm:gollm /app
USER gollm

ENV APP_ENV=production \
    APP_DEBUG=false \
    DATABASE_URL=sqlite:storage/gollm.db \
    SESSION_DRIVER=cookie \
    SESSION_LIFETIME=43200 \
    CACHE_STORE=memory \
    LOG_CHANNEL=stderr

# La base de datos SQLite, backups y claves generadas viven
# aquí: volumen persistente obligatorio.
VOLUME ["/app/storage"]
EXPOSE 8099

HEALTHCHECK --interval=30s --timeout=5s --start-period=15s --retries=3 \
    CMD wget -q -O /dev/null http://127.0.0.1:8099/up || exit 1

ENTRYPOINT ["./docker-entrypoint.sh"]
CMD ["./gollm-api", "serve", "--host", "0.0.0.0", "--port", "8099"]
