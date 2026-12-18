FROM alpine:3.22 AS unpack
ARG TARGETARCH
ARG NODE_VERSION=0.2.1
WORKDIR /release
COPY dist/22frp-node_${NODE_VERSION}_linux_${TARGETARCH}.tar.gz* ./
RUN set -eu; pkg="22frp-node_${NODE_VERSION}_linux_${TARGETARCH}.tar.gz"; \
    test "$(sha256sum "$pkg" | cut -d' ' -f1)" = "$(cut -d' ' -f1 "$pkg.sha256")"; \
    tar xzf "$pkg" frps 22frp-node LICENSE.frp; \
    test "$(./frps -v)" = 0.61.0-22frp2; ./22frp-node version

FROM alpine:3.22
RUN mkdir -p /var/lib/22frp && chown 22022:22022 /var/lib/22frp && chmod 700 /var/lib/22frp
COPY --from=unpack /release/22frp-node /release/frps /release/LICENSE.frp /opt/22frp/bin/
COPY --chmod=755 deploy/entrypoint.sh /usr/local/bin/node-entrypoint
ENV PATH="/opt/22frp/bin:${PATH}"
USER 22022:22022
HEALTHCHECK --interval=10s --timeout=8s --start-period=45s --retries=4 \
  CMD ["22frp-node","status","--health","--config","/var/lib/22frp/config.toml"]
ENTRYPOINT ["node-entrypoint"]
