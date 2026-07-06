# Self-hosting ragdesk on a VPS

One small VM runs the whole stack behind Caddy with automatic HTTPS. Tested
target: an Oracle Always Free Ampere instance (2 OCPU / 12 GB, Ubuntu 24.04,
arm64 — the GHCR images are multi-arch), but any Docker-capable host works.

## 1. Prerequisites

- A VM with ports **22, 80 and 443** reachable. On Oracle Cloud, add ingress
  rules for TCP 80 and 443 to the subnet's security list (only 22 is open by
  default), and remember Ubuntu images also run a local iptables firewall:

  ```bash
  sudo iptables -I INPUT -p tcp --dport 80 -j ACCEPT
  sudo iptables -I INPUT -p tcp --dport 443 -j ACCEPT
  sudo netfilter-persistent save
  ```

- Two DNS **A records** pointing at the VM's public IP, e.g.
  `ragdesk.example.com` (web) and `ragdesk-api.example.com` (api).

## 2. Install Docker

```bash
curl -fsSL https://get.docker.com | sudo sh
sudo usermod -aG docker $USER   # log out & back in
```

## 3. Configure and start

```bash
git clone https://github.com/thefcan/ragdesk.git && cd ragdesk
cp deploy/.env.example deploy/.env
nano deploy/.env                # domains + `openssl rand -hex 32` secrets + Gemini key

docker compose -f deploy/compose.prod.yml --env-file deploy/.env up -d --build
```

First start builds the web image (a few minutes) and pulls api/ai from GHCR;
the api applies database migrations automatically. Verify:

```bash
curl -s https://ragdesk-api.example.com/readyz
curl -s https://ragdesk-api.example.com/version
```

## 4. Updating

```bash
cd ragdesk && git pull
docker compose -f deploy/compose.prod.yml --env-file deploy/.env pull api ai
docker compose -f deploy/compose.prod.yml --env-file deploy/.env up -d --build
```

## 5. Backups

Postgres holds everything that matters. A nightly dump:

```bash
(crontab -l; echo '15 3 * * * docker exec ragdesk-db-1 pg_dump -U ragdesk ragdesk | gzip > $HOME/ragdesk-$(date +\%u).sql.gz') | crontab -
```

Seven rotating files, ~zero cost. Restore with `gunzip -c file.sql.gz |
docker exec -i ragdesk-db-1 psql -U ragdesk ragdesk`.

## Notes

- Only Caddy is exposed; Postgres, Redis and the AI service live on the
  compose-internal network.
- An always-on host never hibernates, so the free-tier wake-ping machinery in
  the clients simply never triggers; `NEXT_PUBLIC_AI_URL` stays empty here.
- Migrating from Render: point the same Gemini key at this stack, re-crawl or
  re-upload documents (or restore a `pg_dump` taken from the Render database),
  then switch DNS.
