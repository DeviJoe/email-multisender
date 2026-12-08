FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 go build -trimpath -o /mailer ./cmd/mailer

FROM alpine:3.23
RUN apk add --no-cache ca-certificates && addgroup -S mailer && adduser -S -G mailer mailer \
    && mkdir -p /var/lib/mailer/images && chown mailer:mailer /var/lib/mailer/images
COPY --from=build /mailer /usr/local/bin/mailer
USER mailer
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/mailer"]
CMD ["serve"]
