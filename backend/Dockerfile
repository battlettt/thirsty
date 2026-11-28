FROM golang:1.25-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /thirsty ./cmd/thirsty

FROM alpine:3.20
RUN adduser -D -u 10001 thirsty
COPY --from=build /thirsty /usr/local/bin/thirsty
USER thirsty
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/thirsty"]
