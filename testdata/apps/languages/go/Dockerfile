FROM golang:1.27-alpine AS build
COPY main.go /src/main.go
RUN CGO_ENABLED=0 go build -o /app /src/main.go

FROM scratch
COPY --from=build /app /app
CMD ["/app"]
