FROM golang:1.23-alpine AS builder
WORKDIR /src
COPY go.mod main.go ./
RUN CGO_ENABLED=0 go build -trimpath -o /pack-analytics-server .

FROM alpine:3.21
RUN apk add --no-cache ca-certificates \
    && addgroup -S ingest \
    && adduser -S -G ingest ingest
COPY --from=builder /pack-analytics-server /usr/local/bin/pack-analytics-server
USER ingest
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/pack-analytics-server"]
