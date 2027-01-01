# Replay Diff

Runs the old and the new version of a web app, sends both the same requests and reports what changed.

It is early. This version compares HTTP responses. It records outbound calls but does not compare them yet. It does not start databases or other services yet, and it does not filter out values that change on every run.

## Run it

You need Git and Docker 25 or newer, on Linux or in WSL 2.

```
CGO_ENABLED=0 go install github.com/JoshFransix/replay-diff/cmd/replay-diff@latest
```

Put `replay-diff.yml` in the root of your repository:

```yaml
version: 1
app:
  port: 8080
  ready: { path: /health, timeout: 30s }
```

Add a scenario in `replay-diff/scenarios/orders.yml`:

```yaml
name: customer places an order
steps:
  - request: POST /api/login
    json: { email: "ana@example.test", password: "secret" }
    save: { token: $.token }
  - request: POST /api/orders
    headers: { Authorization: "Bearer {{token}}" }
    json: { product_id: 1, quantity: 2 }
```

The app cannot reach the internet while it is tested. Its HTTP and HTTPS calls go to a recorder that answers from stubs in `replay-diff.yml`:

```yaml
outbound:
  - match: POST https://api.stripe.com/v1/charges
    respond: { status: 200, json: { id: ch_test, status: succeeded } }
```

A call without a stub gets a 502 and is listed in the report.

Then compare your branch with the commit it started from:

```
replay-diff run --base main
```

The exit code is 0 when nothing at or above the chosen level changed, 1 when something did, and 2 when the run itself failed.

## Limits

- The app needs a Dockerfile and has to start without a database.
- Request bodies are JSON. Forms and file uploads are not supported.
- Response headers are recorded but only the content type is compared.
- Saved text values of 8 characters or more, cookies and authorization headers are hidden in the traces. Everything else is recorded as is, so use test data.
- Apps that accept only their own certificates cannot be recorded. The report says when that happens.
- Submodules are not supported.

## Licence

Apache 2.0
