# 多阶段构建 Dockerfile - Temp Mail
# 支持 amd64 / arm64 多架构构建，使用非 root 用户并通过 capability 绑定 25 端口

FROM --platform=$BUILDPLATFORM golang:1.24-alpine AS builder

ARG TARGETOS=linux
ARG TARGETARCH=amd64

RUN apk add --no-cache git ca-certificates tzdata

WORKDIR /build

COPY go.mod go.sum ./
RUN go mod download

COPY . .

RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build \
    -ldflags="-w -s" \
    -o temp-mail \
    ./cmd/temp-mail

FROM alpine:3.20

RUN apk --no-cache add ca-certificates tzdata libcap && \
    adduser -D -H -u 10001 tempmail

ENV TZ=Asia/Shanghai

WORKDIR /app

COPY --from=builder /build/temp-mail /app/temp-mail
RUN chmod 0755 /app/temp-mail && \
    setcap 'cap_net_bind_service=+ep' /app/temp-mail && \
    chown tempmail:tempmail /app/temp-mail

USER tempmail

EXPOSE 8080 25

ENV HTTP_ADDR=:8080 \
    SMTP_ADDR=:25 \
    DOMAIN=tmp.local \
    MESSAGE_TTL=30m

HEALTHCHECK --interval=30s --timeout=3s --start-period=5s --retries=3 \
    CMD wget -q -O /dev/null http://127.0.0.1:8080/healthz || exit 1

CMD ["/app/temp-mail"]
