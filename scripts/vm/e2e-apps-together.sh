#!/usr/bin/env bash
# VM test: an app that goes through another app's container (a VPN) is updated
# together with it, at moments where both would recreate the same container.
# OLD=1 only reports (to see the collision with an older openraidd).
# Needs a running array and the internet.
set -u
cd "$(dirname "$0")/../.."
source scripts/vm/faultlib.sh
NO_USER=1 fault_start
T=$(mktemp); cat > "$T" <<'P'
import json, ssl, subprocess, sys, threading, time, urllib.request
ctx = ssl._create_unverified_context(); base = 'https://127.0.0.1/api/v1/apps'
def call(m, p='', b=None):
    r = urllib.request.Request(base + p, method=m, data=json.dumps(b).encode() if b is not None else None, headers={'Content-Type': 'application/json'})
    t = urllib.request.urlopen(r, context=ctx, timeout=20).read()
    return json.loads(t) if t else None
def apps(): return {a['name']: a for a in call('GET')}
def sh(c): return subprocess.run(c, shell=True, capture_output=True, text=True).stdout.strip()
def ok(what, good, more=''): print(f"  ok: {what}" if good else f"  FAIL: {what} {more}", flush=True)
def idle(want, n=90):
    for _ in range(n):
        l = apps()
        if len(l) == want and not any(a.get('op') for a in l.values()): return l
        time.sleep(1)
    print('  FAIL: still busy', {n: a.get('op') for n, a in l.items()}); return l
# (what to do with the VPN, seconds until the app's update; below 0: the app first)
cases = [('update', 0), ('update', -1), ('update', 14), ('update', 18), ('restart', 3)]
tags = ['1.28.4', '1.29.3', '1.30.1', '1.31.1', '1.32.1', '1.33.1', '1.34.1', '1.35.0', '1.36.1', '1.37.0']
print('== five pairs on an old image')
# A first app sets the engine up with its folder on the array: images tagged
# before that would be in another place.
call('POST', '', {'name': 'warm', 'acknowledged': True, 'compose': 'services:\n  warm:\n    image: "alpine:3.20"\n    command: "sleep 100000"\n    restart: unless-stopped\n'})
idle(1)
for t in tags: sh(f'docker rmi busybox:{t}; docker tag alpine:3.20 busybox:{t}')
old = sh('docker image inspect -f "{{.Id}}" alpine:3.20')
def compose(n, tag, more): return {'name': n, 'acknowledged': True, 'compose': f'services:\n  {n}:\n    image: "busybox:{tag}"\n    container_name: {n}\n    command: "sleep 100000"\n    restart: unless-stopped\n{more}'}
for i in range(5): call('POST', '', compose(f'vpn{i}', tags[2*i], ''))
time.sleep(4)
for i in range(5): call('POST', '', compose(f'app{i}', tags[2*i+1], f'    network_mode: "container:vpn{i}"\n'))
l = idle(11); del l['warm']
ok('all run on the old image', all(sh(f'docker inspect -f "{{{{.Image}}}}" {n}') == old for n in l) and all(a['state'] == 'running' for a in l.values()), str({n: (a['state'], a.get('error')) for n, a in l.items()}))
print('== both at once')
def pair(i):
    what, wait = cases[i]
    steps = [f'/vpn{i}/{what}', f'/app{i}/update']
    if wait < 0: steps.reverse()
    call('POST', steps[0], {}); time.sleep(abs(wait)); call('POST', steps[1], {})
seen = set(); ts = [threading.Thread(target=pair, args=(i,)) for i in range(5)]
[t.start() for t in ts]; t0 = time.time()
while time.time() - t0 < 180:
    l = apps(); seen |= {a['update'].get('stage') for a in l.values() if a.get('update')}
    if not any(t.is_alive() for t in ts) and not any(a.get('op') for a in l.values()): break
    time.sleep(.3)
print(f'  took {time.time()-t0:.0f} s, stages {sorted(x for x in seen if x)}'); time.sleep(2); l = apps(); del l['warm']
for i, (what, wait) in enumerate(cases):
    v, a = l[f'vpn{i}'], l[f'app{i}']; name = f'VPN {what}, app {wait:+d} s'
    ok(f'{name}: no error', not v.get('error') and not a.get('error'), f"{v.get('error')} | {a.get('error')}"[:300])
    img = {n: sh(f'docker inspect -f "{{{{.Image}}}}" {n}') for n in (f'vpn{i}', f'app{i}')}
    ok(f'{name}: new images', img[f'app{i}'] not in ('', old) and (what != 'update' or img[f'vpn{i}'] not in ('', old)))
    ok(f'{name}: connected', sh(f'docker inspect -f "{{{{.HostConfig.NetworkMode}}}}" app{i}') == 'container:' + sh(f'docker inspect -f "{{{{.Id}}}}" vpn{i}') and sh(f'docker exec app{i} ip -o -4 addr show eth0') != '')
have = sorted(n for n in sh("docker ps -a --format '{{.Names}}'").split() if 'vpn' in n or 'app' in n)
ok('ten containers, none left over', have == sorted(l), str(have))
for n in sorted(l): call('DELETE', f'/{n}?data=1')
idle(1); sh('docker rmi ' + ' '.join('busybox:' + t for t in tags)); call('DELETE', '/warm?data=1')
for _ in range(90):
    if not apps(): break
    time.sleep(1)
ok('cleaned up', not apps())
P
{ echo "cat > /root/together.py <<'PYEND'"; cat "$T"; echo PYEND; echo 'python3 -I /root/together.py 2>&1'; } > "$T.sh"
vm < "$T.sh" | { [ -n "${OLD:-}" ] && sed 's/FAIL/seen/' || cat; }
rm -f "$T" "$T.sh"; echo done
