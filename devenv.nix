{ pkgs, lib, config, ... }:

{
  languages.go = {
    enable = true;
    version = "1.26";
  };

  # Native build deps + the full justfile toolchain.
  packages = with pkgs; [
    pkg-config
    openssl
    git

    just

    # frontend tooling (no root package.json — these are expected as global bins).
    # Pinned to Node 26 to match CI (.github/workflows/ci.yml). Newer Node ships
    # a native global Web Storage API, so a skew here vs CI silently changes
    # jsdom/localStorage behaviour in the Vitest suite.
    nodejs_26
    biome
    typescript   # provides `tsc`
    stylelint

    # helper scripts (tools/check-icons.py, tools/check-missing-translations.py)
    python3

    # API/WebDAV functional tests + the DB-readiness probe in tests/common/spawn-db.sh
    hurl
    netcat-gnu                # provides `nc`
    b3sum                     # storage-integrity check in tests/api/run.sh
  ];

  # Dev Postgres on :5432, matching DATABASE_URL in example.env
  # (postgres://postgres:postgres@localhost:5432/oxicloud).
  services.postgres = {
    enable = true;
    # Pinned to PostgreSQL 18 to match CI (postgres:18-alpine in ci.yml).
    package = pkgs.postgresql_18;
    listen_addresses = "127.0.0.1";
    port = 5432;
    initialDatabases = [ { name = "oxicloud"; } ];
    # devenv's bootstrap superuser is the OS user with trust auth, so the
    # password is not actually checked — but the `postgres` role must exist
    # for the DATABASE_URL above to connect. Extensions per CLAUDE.md.
    initialScript = ''
      CREATE ROLE postgres SUPERUSER LOGIN PASSWORD 'postgres';
      \connect oxicloud
      CREATE EXTENSION IF NOT EXISTS pg_trgm;
      CREATE EXTENSION IF NOT EXISTS ltree;
    '';
  };

  # Load .env (justfile uses `set dotenv-load`); contributor should `cp example.env .env`.
  dotenv.enable = true;

  enterShell = ''
    echo "OxiCloud dev env — Go $(go version | cut -d ' ' -f3), Node $(node --version), Postgres on :5432"
  '';
}
