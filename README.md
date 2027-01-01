# Replay Diff

Runs the old and the new version of a web app, sends both the same requests and reports what changed.

It is early. It does not filter out values that change on every run.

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

If the app uses PostgreSQL 13 or newer, say so and it gets its own server:

```yaml
app:
  port: 8080
  env: { DATABASE_URL: "postgres://app:app@db:5432/app" }
  migrate: npm run migrate
  seed: npm run seed
services:
  db: { engine: postgres, version: "17" }
```

The name `db` is the host the app connects to. Name, user and password are `app` unless you set them. Use `image` in place of `version` for a build with extensions. Every scenario starts from a fresh copy of the seeded database.

The data is prepared once with the old version and copied to the new one. Then the new version's migrations run over it, so `migrate` has to be safe to run again, as it is in a deployment. The new version's own seeder is not tested.

Mail sent to any host on port 25, 465, 587, 1025 or 2525 is recorded and never delivered. If the app uses another port, add a service:

```yaml
services:
  mail: { engine: smtp, port: 3025 }
```

Before the first scenario the app is watched for 3 seconds. What it does in that time, such as polling a queue, is treated as background work and listed in the report. Set `limits.idle` higher if it polls less often.

Then compare your branch with the commit it started from:

```
replay-diff run --base main
```

A report looks like this. It is cut from a run of the PHP shop in `testdata/apps`:

```
1. High. POST /orders sends 2 emails to customer1@example.test, it used to send 1
   Before: "Order 5 confirmed"
   After: "Order 5 confirmed", "Order 5 confirmed"
   Scenario: customer orders and looks at the list, step 1
```

The exit code is 0 when nothing at or above the chosen level changed, 1 when something did, and 2 when the run itself failed.

## Limits

- The app needs a Dockerfile. PostgreSQL and mail are the only services so far.
- Request bodies are JSON. Forms and file uploads are not supported.
- Response headers are recorded but only the content type is compared. Headers of outbound calls are not compared either.
- Query texts are recorded without the values bound to them.
- Saved text values of 8 characters or more, cookies and authorization headers are hidden in the traces. Everything else is recorded as is, so use test data.
- Apps that accept only their own certificates cannot be recorded. The report says when that happens.
- Submodules are not supported.

## Licence

Apache 2.0
