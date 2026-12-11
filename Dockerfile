# syntax=docker/dockerfile:1

FROM golang:1.26.11-alpine AS builder

ENV GOTOOLCHAIN=local

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /app/server ./cmd/server \
    && CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /app/seed-demo ./cmd/seed-demo \
    && CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /app/mock-1c ./cmd/mock-1c \
    && CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /app/platform-admin ./cmd/platform-admin

FROM alpine:3.21

# Set --build-arg INSTALL_RU_CA=false for offline/air-gapped builds.
ARG INSTALL_RU_CA=true

RUN apk add --no-cache ca-certificates tzdata \
    && if [ "${INSTALL_RU_CA}" = "true" ]; then \
        apk add --no-cache --virtual .ca-fetch openssl wget \
        && wget -q --timeout=15 https://gu-st.ru/content/Other/doc/russian_trusted_root_ca.cer -O /tmp/russian_trusted_root_ca.cer \
        && wget -q --timeout=15 https://gu-st.ru/content/Other/doc/russian_trusted_sub_ca.cer -O /tmp/russian_trusted_sub_ca.cer \
        && (openssl x509 -inform DER -in /tmp/russian_trusted_root_ca.cer -out /usr/local/share/ca-certificates/russian_trusted_root_ca.crt 2>/dev/null \
            || openssl x509 -inform PEM -in /tmp/russian_trusted_root_ca.cer -out /usr/local/share/ca-certificates/russian_trusted_root_ca.crt) \
        && (openssl x509 -inform DER -in /tmp/russian_trusted_sub_ca.cer -out /usr/local/share/ca-certificates/russian_trusted_sub_ca.crt 2>/dev/null \
            || openssl x509 -inform PEM -in /tmp/russian_trusted_sub_ca.cer -out /usr/local/share/ca-certificates/russian_trusted_sub_ca.crt) \
        && openssl x509 -noout -in /usr/local/share/ca-certificates/russian_trusted_root_ca.crt \
        && openssl x509 -noout -in /usr/local/share/ca-certificates/russian_trusted_sub_ca.crt \
        && update-ca-certificates \
        && rm -f /tmp/russian_trusted_root_ca.cer /tmp/russian_trusted_sub_ca.cer \
        && apk del .ca-fetch; \
    fi

WORKDIR /app

RUN addgroup -S -g 10001 flowops && adduser -S -D -H -u 10001 -G flowops flowops \
    && chown 10001:10001 /app

COPY --from=builder --chown=10001:10001 /app/server /app/server
COPY --from=builder --chown=10001:10001 /app/seed-demo /app/seed-demo
COPY --from=builder --chown=10001:10001 /app/mock-1c /app/mock-1c
COPY --from=builder --chown=10001:10001 /app/platform-admin /app/platform-admin
COPY --chown=10001:10001 web/ /app/web/
COPY --chown=10001:10001 knowledge_base/ /app/knowledge_base/
COPY --chown=10001:10001 LICENSE NOTICE THIRD_PARTY_NOTICES.md /app/

USER 10001:10001

EXPOSE 8080

HEALTHCHECK --interval=15s --timeout=5s --start-period=15s --retries=3 \
    CMD wget -qO- http://127.0.0.1:8080/api/health || exit 1

CMD ["/app/server"]
