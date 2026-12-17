# Pack Analytics server

This HTTP ingest service receives Pack Analytics 2.0.x heartbeats and stores metrics in InfluxDB 2.7.

## HTTP endpoints

- `GET /`
- `GET /healthz`
- `POST /v1/heartbeat`

## InfluxDB measurements

- `heartbeat`
- `active_sessions`

See the [deployment guide](docs/deployment.md) for deployment, Grafana configuration, and Flux queries.
