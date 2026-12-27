FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/ ./cmd/...

# Local development only. It is not part of the application image.
FROM gcr.io/distroless/static-debian12:nonroot AS fakemayar
COPY --from=build /out/fakemayar /fakemayar
EXPOSE 9090
ENTRYPOINT ["/fakemayar"]

FROM gcr.io/distroless/static-debian12:nonroot AS app
COPY --from=build /out/payrecon /payrecon
EXPOSE 8080
ENTRYPOINT ["/payrecon"]
CMD ["serve"]
