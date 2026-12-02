FROM node:26-alpine AS web
WORKDIR /w
COPY web/package.json web/package-lock.json ./
RUN npm ci --ignore-scripts
COPY web/ ./
RUN npm run build

FROM golang:1.27-alpine AS build
ARG VERSION=dev
WORKDIR /s
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=web /w/dist ./web/dist
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=$VERSION" -o /tim ./cmd/tim

FROM alpine:3
RUN apk add --no-cache ca-certificates tzdata
COPY --from=build /tim /usr/local/bin/tim
ENTRYPOINT ["/usr/local/bin/tim"]
