FROM golang:1.27.5-alpine AS build

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/tether ./src/cmd

FROM alpine:3.23

RUN adduser -D -H tether
COPY --from=build /out/tether /usr/local/bin/tether

USER tether
EXPOSE 5000

CMD ["tether"]
