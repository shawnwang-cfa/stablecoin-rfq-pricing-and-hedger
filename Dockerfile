# Multi-stage production build for stablecoin-rfq-pricing-and-hedger
FROM golang:1.24-alpine AS builder
WORKDIR /src
COPY go.mod ./
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/rfq-server ./cmd/rfq-server

FROM alpine:3.21
RUN adduser -D -u 10001 desk
USER desk
COPY --from=builder /out/rfq-server /usr/local/bin/rfq-server
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/rfq-server", "-addr", ":8080"]
