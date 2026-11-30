# syntax=docker/dockerfile:1
FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/agentcall ./cmd/agentcall

FROM alpine:3.22
RUN apk add --no-cache ffmpeg ca-certificates tzdata && adduser -D -u 10001 agentcall && mkdir -p /data && chown agentcall /data
COPY --from=build /out/agentcall /usr/local/bin/agentcall
USER agentcall
VOLUME /data
EXPOSE 8080
ENV AGENTCALL_CONFIG=/etc/agentcall/config.yaml
HEALTHCHECK --interval=30s --timeout=3s CMD wget -qO- http://127.0.0.1:8080/healthz || exit 1
ENTRYPOINT ["agentcall"]
CMD ["serve"]
