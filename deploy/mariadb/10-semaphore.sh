#!/bin/bash
# Creates Semaphore's database and account next to ai-o11y's, on the first
# start of an empty MariaDB volume (docker-entrypoint-initdb.d). Semaphore
# keeps its own tables there; ai-o11y never reads them.
set -euo pipefail
: "${SEMAPHORE_DB_PASSWORD:?SEMAPHORE_DB_PASSWORD is not set}"
pw=${SEMAPHORE_DB_PASSWORD//\'/\'\'}
mariadb -uroot -p"$MARIADB_ROOT_PASSWORD" <<SQL
CREATE DATABASE IF NOT EXISTS \`${SEMAPHORE_DB_NAME:-semaphore}\` CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;
CREATE USER IF NOT EXISTS '${SEMAPHORE_DB_USER:-semaphore}'@'%' IDENTIFIED BY '${pw}';
GRANT ALL PRIVILEGES ON \`${SEMAPHORE_DB_NAME:-semaphore}\`.* TO '${SEMAPHORE_DB_USER:-semaphore}'@'%';
FLUSH PRIVILEGES;
SQL
