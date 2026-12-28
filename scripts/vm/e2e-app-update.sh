#!/usr/bin/env bash
# VM test: updating apps shows how far it is. Two updates work, one does not
# start and goes back. Needs a running array and the internet.
set -u
cd "$(dirname "$0")/../.."
source scripts/vm/vmlib.sh
source scripts/vm/netlib.sh
IP=$(vmip | tr -d '\r')
a() { at "$IP" "$1" "/api/v1/apps$2" "${3:-}"; }
check() { if [ "$2" = "$3" ]; then echo "  ok: $1"; else echo "  FAIL: $1: got '$2', expected '$3'"; fi; }
NEW="nginx:1.27-alpine redis:7.2-alpine postgres:16-alpine"

echo "== three apps on an old image"
# A first app sets the engine up with its folder on the array.
a POST '' '{"name":"warm","compose":"services:\n  warm:\n    image: traefik/whoami\n    restart: unless-stopped\n"}' | cut -c1-80
for i in $(seq 1 30); do con 'docker ps --format "{{.Names}}"' | grep -q '^warm-warm-1' && break; sleep 2; done
# Something small under the names of the images: updating downloads the real ones.
con "systemctl start docker; docker pull -q traefik/whoami; docker rmi $NEW 2>/dev/null; docker image prune -f; for i in $NEW; do docker tag traefik/whoami \$i; done" >/dev/null
for x in web:nginx:1.27-alpine kv:redis:7.2-alpine db:postgres:16-alpine; do
	n=${x%%:*}; a POST '' "{\"name\":\"$n\",\"compose\":\"services:\\n  $n:\\n    image: \\\"${x#*:}\\\"\\n    restart: unless-stopped\\n\"}" | cut -c1-80
done
# Inside the VM: it asks often, and WSL cannot reach the VM by itself.
T=$(mktemp); cat > "$T" <<'P'
import json, ssl, time, urllib.request
ctx = ssl._create_unverified_context(); base = 'https://127.0.0.1/api/v1/apps'
def call(m, p='', b=None):
    r = urllib.request.Request(base + p, method=m, data=b, headers={'Content-Type': 'application/json'})
    t = urllib.request.urlopen(r, context=ctx, timeout=20).read()
    return json.loads(t) if t else None
def apps(): return {a['name']: a for a in call('GET') if a['name'] != 'warm'}
def ok(what, good, more=''): print(f"  ok: {what}" if good else f"  FAIL: {what} {more}", flush=True)
for _ in range(60):
    l = apps()
    if len(l) == 3 and all(a['state'] == 'running' and not a.get('op') for a in l.values()): break
    time.sleep(2)
ok('all run', all(a['state'] == 'running' for a in l.values()), str(l)[:500])
ok('no progress before', not any(a.get('update') for a in l.values()))
print('== update all'); 
for n in l: call('POST', f'/{n}/update', b'{}')
seen = {n: [] for n in l}; most = {n: 0 for n in l}; mixed = False; end = time.time() + 300
while time.time() < end:
    l = apps()
    for n, a in l.items():
        u = a['update']; k = (u['state'], u.get('stage', ''), u['percent']); most[n] = max(most[n], u.get('bytes', 0))
        if not seen[n] or seen[n][-1] != k: seen[n].append(k)
    st = [a['update']['state'] for a in l.values()]
    mixed |= 'running' in st and len(set(st)) > 1
    if 'running' not in st: break
    time.sleep(.4)
for n, s in seen.items(): print(f"  {n}: {most[n]/1e6:.0f} MB, " + ' '.join(f"{x[1] or x[0]}:{x[2]}" for x in s))
for n, s in seen.items():
    run = [x for x in s if x[0] == 'running']
    ok(f'{n}: only forward', all(x[2] <= y[2] for x, y in zip(s, s[1:])))
    ok(f'{n}: steps while downloading', len({x[2] for x in run if x[1] == 'pull'}) >= 3 and most[n] > 5e6, str(run))
ok('web and kv done', all(seen[n][-1] == ('done', '', 100) for n in ('web', 'kv')))
ok('web was checked', any(x[1] == 'check' for x in seen['web']))
ok('db went back', seen['db'][-1][0] == 'failed' and '되돌렸습니다' in l['db'].get('error', ''), l['db'].get('error', ''))
ok('finished and running ones seen together', mixed)
time.sleep(3); l = apps(); ok('all run after it', all(a['state'] == 'running' for a in l.values()), str({n: a['state'] for n, a in l.items()}))
print('== nothing new'); call('POST', '/web/update', b'{}'); l = apps(); ok('a new run holds only this app', [n for n, a in l.items() if a.get('update')] == ['web'])
for _ in range(60):
    l = apps()
    if not l['web'].get('op'): break
    time.sleep(1)
ok('done', l['web']['update'] == {'state': 'done', 'percent': 100}, str(l['web']['update']))
for n in l: call('DELETE', f'/{n}?data=1')
for _ in range(60):
    if not apps(): break
    time.sleep(1)
ok('cleaned up', not apps())
P
push_file "$T" /root/app-update.py >/dev/null; rm -f "$T"
con 'cd /root; systemd-run --unit=app-update --collect sh -c "python3 -I /root/app-update.py > /root/app-update.log 2>&1; echo END >> /root/app-update.log"' >/dev/null
for i in $(seq 1 60); do sleep 8; L=$(con 'cat /root/app-update.log' | grep -v '^###'); echo "$L" | grep -q '^END' && break; done; echo "$L"
con "docker rmi $NEW; docker image prune -f" >/dev/null
a DELETE '/warm?data=1' >/dev/null
echo done
