FROM golang:1.25.14-bookworm AS build
WORKDIR /src
ARG GAMES_VERSION=0.1.0
COPY apps/web/go.mod apps/web/*.go ./
COPY apps/web/static/ ./static/
RUN CGO_ENABLED=0 GOTOOLCHAIN=local go build -trimpath -ldflags="-s -w -X main.version=${GAMES_VERSION}" -o /out/games .
RUN install -d -m 0700 /out/uploads /out/imports /out/accounts && touch /out/uploads/.keep /out/imports/.keep /out/accounts/.keep

FROM scratch
ARG GAMES_VERSION=0.1.0
ARG GAMES_SOURCE_SHA
LABEL org.opencontainers.image.title="Games Server" \
      org.opencontainers.image.source="https://github.com/everyonesoftware/games" \
      org.opencontainers.image.revision="${GAMES_SOURCE_SHA}" \
      org.opencontainers.image.version="${GAMES_VERSION}"
COPY --from=build /out/games /games
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build --chown=65532:65532 --chmod=0700 /out/uploads/ /uploads/
COPY --from=build --chown=65532:65532 --chmod=0700 /out/imports/ /imports/
COPY --from=build --chown=65532:65532 --chmod=0700 /out/accounts/ /accounts/
WORKDIR /library
USER 65532:65532
EXPOSE 8080
HEALTHCHECK --interval=15s --timeout=3s --start-period=5s --retries=3 CMD ["/games", "-healthcheck"]
ENTRYPOINT ["/games"]
CMD ["-listen", "0.0.0.0:8080", "-library", "/library"]
