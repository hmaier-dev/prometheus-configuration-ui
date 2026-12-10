# ---- build ----
FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/promgui .

# promtool für die Validierung vor jedem Commit
FROM prom/prometheus:v3.5.0 AS prom

# ---- runtime ----
FROM alpine:3.22
RUN apk add --no-cache git ca-certificates tzdata \
 && adduser -D -u 10001 promgui \
 && mkdir -p /data /certs && chown promgui /data
COPY --from=prom /bin/promtool /usr/local/bin/promtool
COPY --from=build /out/promgui /usr/local/bin/promgui
USER promgui
ENV DATA_DIR=/data LISTEN_ADDR=:8080 EXTRA_CA_CERTS=/certs
VOLUME /data
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=3s CMD wget -qO- http://127.0.0.1:8080/healthz || exit 1
ENTRYPOINT ["/usr/local/bin/promgui"]
