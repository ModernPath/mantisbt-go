# Browser regression for project selection and issue reporting

Run the production Go binary through Playwright over local HTTPS. The test
generates a synthetic account and TLS certificate in a temporary directory.
It loads the target migrations into a unique schema and connects the binary
through a fixture-scoped role with the application's runtime grants.

Run from `target/` with Go, OpenSSL, `psql`, Docker, and Python available.

```sh
python3 -m pip install playwright
python3 -m playwright install chromium
./tests/run.sh
```

The runner starts PostgreSQL 16 on an automatically assigned loopback port,
runs the Go race suite and vet, and exercises the workspace over HTTPS. It
removes its database container on exit. Set
`MANTIS_PILOT_BROWSER_CHANNEL=chrome` to use an installed Google Chrome.

To run just the browser test with an existing disposable PostgreSQL 16
fixture, set `MANTIS_PILOT_PG_DSN` to its loopback PostgreSQL URI and run
`python3 tests/browser/projects.py`. The browser test drops its fixture
schema and role when it exits.

The test covers sign-in, project selection and reload, Back with current and
revoked project access, persisted page restoration and cookie stability. It
also submits an issue using the deployed Projects provider and reads the
issue, creation history and submission receipt from PostgreSQL.
