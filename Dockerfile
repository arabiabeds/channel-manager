# 1. Admin interface -> web/dist
FROM node:22-alpine AS web
WORKDIR /web
COPY web/package.json web/package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY web/ ./
RUN npm run build

# 2. Binary with the built interface embedded (web/embed.go)
FROM golang:1.26-alpine AS build
WORKDIR /src
ENV CGO_ENABLED=0 GOTOOLCHAIN=local
ARG VERSION=dev
# Dependencies are vendored (one of them is a private module).
COPY . .
RUN rm -rf web/dist web/node_modules
COPY --from=web /web/dist ./web/dist
RUN go build -mod=vendor -trimpath -ldflags "-s -w -X main.Version=${VERSION}" -o /out/channel-manager ./cmd/channel-manager

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/channel-manager /channel-manager
USER nonroot:nonroot
EXPOSE 8080
HEALTHCHECK --interval=15s --timeout=5s --start-period=20s --retries=3 CMD ["/channel-manager", "healthcheck"]
ENTRYPOINT ["/channel-manager"]
CMD ["serve"]
