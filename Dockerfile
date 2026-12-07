FROM golang:1.27-alpine AS builder

ENV GOPROXY="https://proxy.golang.org"
ENV CGO_ENABLED=0

WORKDIR /app

COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN go build -ldflags="-s -w" -o /server .

FROM alpine:3.24

LABEL org.opencontainers.image.source=https://github.com/icco/aniplaxt
LABEL org.opencontainers.image.description="Plex webhooks to AniList"
LABEL org.opencontainers.image.licenses=MIT

RUN apk upgrade --no-cache ca-certificates ca-certificates-bundle && apk add --no-cache ca-certificates tzdata

ENV NAT_ENV="production"

EXPOSE 8080

RUN adduser -S -u 1001 app && mkdir /data && chown app /data
USER app
VOLUME /data

COPY --from=builder /server /server

CMD ["/server"]
