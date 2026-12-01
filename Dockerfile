# Build a static wraith binary (pure-Go SQLite, no CGO) and run the live UI.
FROM golang:1.23-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/wraith ./cmd/wraith

FROM alpine:3.20
RUN adduser -D -u 10001 wraith
COPY --from=build /out/wraith /usr/local/bin/wraith
USER wraith
ENV PORT=8080
EXPOSE 8080
# Offline by default: mock provider, in-memory ledger, no credentials needed.
CMD ["sh", "-c", "exec wraith serve -addr :${PORT} -turn-delay 500ms"]
