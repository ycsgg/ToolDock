# syntax=docker/dockerfile:1.7
FROM debian:bookworm-slim

ARG APT_MIRROR=
ENV DEBIAN_FRONTEND=noninteractive

RUN if [ -n "$APT_MIRROR" ]; then \
      sed -i "s|http://deb.debian.org|${APT_MIRROR}|g; s|http://security.debian.org|${APT_MIRROR}|g" /etc/apt/sources.list.d/debian.sources 2>/dev/null || true; \
    fi && \
    echo "wireshark-common wireshark-common/install-setuid boolean false" | debconf-set-selections && \
    apt-get update && \
    apt-get install -y --no-install-recommends \
      tshark binwalk libimage-exiftool-perl jq ripgrep xxd file p7zip-full unzip tcpdump binutils && \
    rm -rf /var/lib/apt/lists/* && \
    mv /usr/bin/binwalk /usr/bin/binwalk.real

COPY binwalk-wrapper.sh /usr/bin/binwalk
RUN chmod 755 /usr/bin/binwalk
