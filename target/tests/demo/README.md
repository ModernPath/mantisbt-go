# Run the full Go demo

From the repository root, run:

```sh
python3 target/tests/demo/full_app.py
```

You need Python 3, Go, Docker with the `postgres:16-alpine` image available, and OpenSSL. The launcher prints the workspace and report links, a shared disposable password, and usernames for the Reporter, Conversation Manager, and AI maintainer. Open the HTTPS links locally and accept the warning for the generated self-signed certificate. The numeric aliases `7601` and `6621` open the imported conversation and AI source issue, respectively. AI suggestions come from the app's deterministic local provider.

Press Enter or Ctrl+C to stop the server. The launcher removes its PostgreSQL container and temporary files. Each run creates fresh synthetic data in a database reachable only on loopback. `full_app_seed.sql` contains the synthetic schema, rows, and narrow runtime grants. The launcher generates the roles and credentials at startup. The database is a disposable demo fixture.

For an automated HTTPS check of the report continuation, numeric jump, conversation view, and AI approval, run:

```sh
python3 target/tests/demo/full_app.py --check
```

The check trusts only the disposable certificate for the local server. It runs without a browser or Playwright.
