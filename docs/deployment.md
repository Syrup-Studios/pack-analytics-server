# Deployment

## Docker Compose

Copy `.env.example` to `.env`. Replace the password, admin token, and hash salt with strong secrets. Keep the salt stable so that install hashes stay consistent. To accept only specified pack IDs, set `ALLOWED_PACKS` to a comma-separated list.

Compose reads `.env` from the project directory. To supply values inline, put environment variable assignments before the command instead. For example, this command starts the stack with all required values supplied inline. Replace the example secrets first.

```sh
INFLUXDB_USERNAME=analytics-admin \
  INFLUXDB_PASSWORD='replace-with-a-strong-password' \
  INFLUXDB_ADMIN_TOKEN='replace-with-a-random-admin-token' \
  INFLUX_ORG=pack-analytics \
  INFLUX_BUCKET=pack-analytics \
  HASH_SALT='replace-with-a-random-salt' \
  docker compose up -d --no-build
```

To pull the prebuilt ingest image from GitHub Container Registry (GHCR) and start the stack, run:

```sh
docker compose pull ingest
docker compose up -d --no-build
```

The default ingest image is `ghcr.io/syrup-studios/pack-analytics-server:latest`. Set `INGEST_IMAGE` to use a different image or tag. If the image requires authentication, sign in with `docker login ghcr.io` before pulling it.

To build the ingest image from source and start the stack, run:

```sh
docker compose pull influxdb
docker compose build ingest
docker compose up -d --no-build --pull never
```

Include the required values with each Compose command if using inline assignments.

InfluxDB creates the initial account, organization, and bucket when the named data volume is empty. The ingest service uses the admin token when `INFLUX_TOKEN` is empty. After setup, create a token with write access to the analytics bucket and set `INFLUX_TOKEN` to that token. Apply the change with `docker compose up -d --no-build ingest`. Supply the same required values again if using inline assignments.

## HTTPS reverse proxy

Configure a reverse proxy with a TLS certificate for the public hostname. Forward `POST /v1/heartbeat` to the ingest service on port 8080. For a proxy on the same host, use `http://127.0.0.1:8080` with the default Compose settings. If the proxy runs on another host, set `INGEST_BIND` to a private interface that the proxy can reach.

Disable access logs for the heartbeat route to keep client IP addresses out of those logs. Configure Pack Analytics to send heartbeats to the public HTTPS URL for that route.

## Grafana data source

1. In InfluxDB 2.7, create a token with read access to the analytics bucket.
2. In Grafana, add an **InfluxDB** data source and select **Flux** as the query language.
3. Set **URL** to an address that the Grafana server can reach. Use `http://127.0.0.1:8086` if Grafana runs directly on the Compose host. For Grafana on another host, set `INFLUXDB_BIND` to a reachable private interface and use that address. Keep port 8086 private.
4. Set **Organization** to the value of `INFLUX_ORG` and **Default Bucket** to the value of `INFLUX_BUCKET`. Enter the read token in **Token** and select **Save & test**.

See the [Grafana InfluxDB data source guide](https://grafana.com/docs/grafana/latest/datasources/influxdb/configure/).

## Flux queries

Start each active-session query with this block. Use a time series panel. The service writes a snapshot every 60 seconds by default. It writes one zero snapshot when a group becomes inactive. A restart clears the in-memory sessions.

```flux
active = from(bucket: v.defaultBucket)
  |> range(start: v.timeRangeStart, stop: v.timeRangeStop)
  |> filter(fn: (r) => r._measurement == "active_sessions")
```

### Active clients

```flux
active
  |> filter(fn: (r) => r.side == "client" and r._field == "sessions")
  |> group(columns: ["pack", "_time"])
  |> sum()
  |> group(columns: ["pack"])
  |> sort(columns: ["_time"])
```

### Active servers and player count

```flux
active
  |> filter(fn: (r) => r.side == "server" and
    (r._field == "sessions" or r._field == "server_players"))
  |> group(columns: ["pack", "_field", "_time"])
  |> sum()
  |> group(columns: ["pack", "_field"])
  |> sort(columns: ["_time"])
```

### Pack version breakdown

```flux
active
  |> filter(fn: (r) => r._field == "sessions")
  |> map(fn: (r) => ({r with pack_version:
    if exists r.pack_version then r.pack_version else "(unspecified)"}))
```

### Singleplayer and multiplayer

These counts use each active client's current mode.

```flux
active
  |> filter(fn: (r) => r.side == "client" and
    (r._field == "singleplayer_sessions" or r._field == "multiplayer_sessions"))
  |> group(columns: ["pack", "_field", "_time"])
  |> sum()
  |> group(columns: ["pack", "_field"])
  |> sort(columns: ["_time"])
```

### OS, Java, and RAM

Use a table panel. This query shows the latest report for each client install and pack in the selected time range. RAM is the maximum memory available to Java, in MB.

```flux
from(bucket: v.defaultBucket)
  |> range(start: v.timeRangeStart, stop: v.timeRangeStop)
  |> filter(fn: (r) => r._measurement == "heartbeat" and r.side == "client" and
    contains(value: r._field, set: ["install_hash", "java", "max_memory_mb"]))
  |> pivot(rowKey: ["_time"], columnKey: ["_field"], valueColumn: "_value")
  |> group(columns: ["pack", "install_hash"])
  |> sort(columns: ["_time"])
  |> last(column: "install_hash")
  |> keep(columns: ["pack", "install_hash", "os", "java", "max_memory_mb"])
  |> group()
```
