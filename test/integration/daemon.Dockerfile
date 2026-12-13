# Test image for the host daemon. Files are copied in so they are root-owned,
# as /etc/leyna would be on a real host.
FROM gcr.io/distroless/static-debian12
COPY leyna /usr/local/bin/leyna
COPY daemon.yaml /etc/leyna/daemon.yaml
COPY coolify.token /etc/leyna/coolify.token
ENTRYPOINT ["/usr/local/bin/leyna", "daemon", "--config", "/etc/leyna/daemon.yaml"]
