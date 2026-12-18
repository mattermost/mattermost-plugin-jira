#!/bin/sh
# Creates a throwaway CA and a certificate for the Atlassian hosts that released plugin bundles call
# directly, plus a CA bundle (system roots plus the throwaway CA) for Mattermost's SSL_CERT_FILE.
# Runs in the `atlassian-certs` service of docker-compose.upgrade.yml.
set -eu

HOSTS="$ATLASSIAN_HOSTS"

cd /certs

# The volume outlives `docker compose up`; reuse it while it covers the same hosts.
if [ -f gateway.crt ] && [ -f gateway.key ] && [ -f ca-bundle.crt ] && [ "$(cat hosts 2>/dev/null)" = "$HOSTS" ]; then
  exit 0
fi

openssl req -x509 -newkey rsa:2048 -nodes -days 3650 -keyout ca.key -out ca.crt \
  -subj "/CN=Fake Atlassian E2E CA" \
  -addext "basicConstraints=critical,CA:TRUE" -addext "keyUsage=critical,keyCertSign,cRLSign"

SAN=""
for host in $HOSTS; do
  SAN="${SAN:+$SAN,}DNS:$host"
done
openssl req -newkey rsa:2048 -nodes -keyout gateway.key -out gateway.csr -subj "/CN=api.atlassian.com"
printf "subjectAltName=%s\nextendedKeyUsage=serverAuth\nbasicConstraints=CA:FALSE\n" "$SAN" > san.ext
openssl x509 -req -in gateway.csr -CA ca.crt -CAkey ca.key -CAcreateserial -days 825 -extfile san.ext -out gateway.crt

cat /etc/ssl/certs/ca-certificates.crt ca.crt > ca-bundle.crt
printf "%s" "$HOSTS" > hosts
chmod 644 ./*
