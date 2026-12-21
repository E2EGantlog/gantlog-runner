# Imagen del runner: corre trabajos con el ejecutor docker usando el Docker de la máquina
# (monta /var/run/docker.sock) o con el ejecutor shell dentro de esta imagen.
FROM golang:1.24-alpine AS build
WORKDIR /src
COPY go.mod ./
COPY . .
ARG VERSION=dev
ARG COMMIT=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X github.com/E2EGantlog/gantlog-runner/internal/version.Version=${VERSION} -X github.com/E2EGantlog/gantlog-runner/internal/version.Commit=${COMMIT}" -o /gantlog-runner ./cmd/gantlog-runner

FROM alpine:3
RUN apk add --no-cache git docker-cli ca-certificates bash \
    && adduser -D -h /home/runner runner
COPY --from=build /gantlog-runner /usr/local/bin/gantlog-runner
ENV GANTLOG_RUNNER_CONFIG=/etc/gantlog-runner/config.toml
VOLUME ["/etc/gantlog-runner"]
ENTRYPOINT ["gantlog-runner"]
CMD ["run"]
