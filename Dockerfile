FROM golang:1.25.14-bookworm AS build
WORKDIR /src
COPY apps/web/go.mod apps/web/server.go ./
COPY apps/web/static/ ./static/
RUN CGO_ENABLED=0 GOTOOLCHAIN=local go build -trimpath -ldflags="-s -w" -o /out/games .

FROM scratch
LABEL org.opencontainers.image.title="Games Server" org.opencontainers.image.version="0.1.0"
COPY --from=build /out/games /games
WORKDIR /library
USER 65532:65532
EXPOSE 8080
HEALTHCHECK --interval=15s --timeout=3s --start-period=5s --retries=3 CMD ["/games", "-healthcheck"]
ENTRYPOINT ["/games"]
CMD ["-listen", "0.0.0.0:8080", "-library", "/library"]
