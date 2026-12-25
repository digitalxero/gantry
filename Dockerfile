# Build the exact Linux binary first with "task product".
FROM docker.io/library/alpine:3.23
RUN apk add --no-cache ca-certificates git
COPY --chmod=0555 dist/gantry /usr/local/bin/gantry
USER 65532:65532
ENTRYPOINT ["/usr/local/bin/gantry"]
