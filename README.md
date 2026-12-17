# Pack Analytics server

This stack receives Pack Analytics 2.0.x heartbeats and stores metrics in InfluxDB 2.7. Use your existing Grafana instance to query the metrics.

## Setup

1. Run `cp .env.example .env`.
2. Edit `.env`. Replace the password, admin token, and hash salt with strong secrets. Keep the salt stable to keep install hashes consistent. Set `ALLOWED_PACKS` to a comma-separated list to accept only those pack IDs.
3. Run `docker compose up -d`. InfluxDB creates the initial account, organization, and bucket when the data volume is empty.
4. Put an HTTPS reverse proxy in front of ingest on port 8080. Forward `POST /v1/heartbeat` and disable access logs for that route to keep client IP addresses out of the logs. Point the mod at the HTTPS endpoint.

After setup, you can create a token with write access to the analytics bucket. Set `INFLUX_TOKEN` to that token and run `docker compose up -d ingest`. The ingest service uses the admin token when `INFLUX_TOKEN` is empty.

## Grafana data source

1. Create an InfluxDB token with read access to the analytics bucket.
2. In Grafana, add an **InfluxDB** data source and select **Flux** as the query language.
3. Set **URL** to an address that the Grafana server can reach. Use `http://127.0.0.1:8086` if Grafana runs directly on the same host. For Grafana on another host, use a private address and set `INFLUXDB_BIND` to a reachable interface. Keep port 8086 private.
4. Set **Organization** to `INFLUX_ORG` and **Default Bucket** to `INFLUX_BUCKET`. Enter the read token in **Token** and select **Save & test**.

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
