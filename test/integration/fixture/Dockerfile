# Integration fixture following docs/coolify.md. The leyna binary comes from
# a named stage; the final image is distroless (no shell).
FROM scratch AS leyna-bin
COPY leyna /leyna

FROM gcr.io/distroless/nodejs22-debian12:nonroot
COPY server.js /app/server.js
COPY --from=leyna-bin /leyna /usr/local/bin/leyna
ENTRYPOINT ["/usr/local/bin/leyna", "exec-file", "/run/secrets/bundle.json", "--required", "APP_SECRET", "--"]
CMD ["/nodejs/bin/node", "/app/server.js"]
