#!/bin/sh
# Claves de primer arranque: si APP_KEY o ENCRYPTION_KEY no
# vienen en el entorno, se generan una vez y quedan en el
# volumen storage (permisos 600), para que
# `docker compose up` funcione sin configurar nada y los
# reinicios sigan descifrando lo guardado. Definirlas en el
# entorno (docker-compose.yml) tiene precedencia y es lo
# recomendado en producción.
set -eu
mkdir -p storage
umask 077

if [ -z "${ENCRYPTION_KEY:-}" ]; then
    if [ ! -s storage/.docker-encryption-key ]; then
        head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n' > storage/.docker-encryption-key
    fi
    ENCRYPTION_KEY="$(cat storage/.docker-encryption-key)"
    export ENCRYPTION_KEY
fi

if [ -z "${APP_KEY:-}" ]; then
    if [ ! -s storage/.docker-app-key ]; then
        printf 'base64:%s' "$(head -c 32 /dev/urandom | base64 | tr -d '\n')" > storage/.docker-app-key
    fi
    APP_KEY="$(cat storage/.docker-app-key)"
    export APP_KEY
fi

exec "$@"
