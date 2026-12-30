# syntax=docker/dockerfile:1

# The PostgreSQL that Velrod's database template runs: the official image, with the extensions people look for in a hosted one
# from the PostgreSQL project's own packages. CREATE EXTENSION turns them on: vector, postgis and pg_cron.
#
#   docker build --build-arg SERIES=18 -t velrod-postgres images/postgres

# Always this Debian release: another sorts text its own way, which breaks the indexes of databases that are there already
ARG SERIES=18
FROM postgres:${SERIES}-trixie
RUN apt-get update \
    && apt-get install -y --no-install-recommends \
      "postgresql-$PG_MAJOR-cron" "postgresql-$PG_MAJOR-pgvector" "postgresql-$PG_MAJOR-postgis-3" \
    && rm -rf /var/lib/apt/lists/*
LABEL org.opencontainers.image.title="PostgreSQL for Velrod" \
      org.opencontainers.image.description="The official PostgreSQL image with pgvector, PostGIS and pg_cron" \
      org.opencontainers.image.source="https://github.com/velrod-dev/velrod"
