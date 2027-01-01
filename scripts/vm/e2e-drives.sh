#!/usr/bin/env bash
# Cloud drives (internal/drives) in the test VM: a WebDAV server on the VM
# itself plays the cloud; it is stopped, and rclone killed, on purpose.
#   bash scripts/vm/e2e-drives.sh
# Needs a running array, and rclone in the image (or copied to /usr/bin).
source scripts/vm/faultlib.sh
fault_start
trap 'vm <<<"systemctl stop fakecloud 2>/dev/null; true" >/dev/null' EXIT
vm <<'V' | tee "$TMP/out"
cat > /run/t.py <<'P'
import json,os,ssl,subprocess as sp,time,urllib.request as u,urllib.error,signal,glob
C=ssl._create_unverified_context(); M='/mnt/drives/cloud'
def api(m,p,b=None):
    r=u.Request('https://127.0.0.1/api/v1'+p,method=m,data=None if b is None else json.dumps(b).encode(),headers={'Content-Type':'application/json'})
    try:
        d=u.urlopen(r,context=C,timeout=90).read(); return 200,(json.loads(d) if d else None)
    except urllib.error.HTTPError as e: return e.code,json.loads(e.read())['error']
def sh(c,t=60):
    try: r=sp.run(c,shell=True,capture_output=True,text=True,timeout=t); return r.returncode,(r.stdout+r.stderr).strip()
    except sp.TimeoutExpired: return 'TIMEOUT',''
def ok(what,good,more=''): print('   '+('ok' if good else 'FAIL')+': '+what+('' if good else ' | '+str(more)[:400]),flush=True)
def drive(): return next((d for d in api('GET','/drives')[1] if d['name']=='cloud'),None)
def until(f,t=45):
    e=time.time()+t
    while time.time()<e:
        if f(): return True
        time.sleep(1)
    return False
def server(on): sh('systemctl stop fakecloud; systemctl reset-failed fakecloud 2>/dev/null'); on and sh('systemd-run --unit=fakecloud --collect /usr/bin/rclone serve webdav /run/cloud --addr 127.0.0.1:8099 --user me --pass pw-123'); time.sleep(1)
sh("rm -rf /run/cloud; mkdir -p '/run/cloud/영화/가족 여행' /run/cloud/other; head -c 30000000 /dev/urandom > '/run/cloud/영화/가족 여행/첫날 #1 100%.mkv'; echo hi > /run/cloud/readme.txt")
server(True)
sh('systemctl start docker'); sh('docker pull -q busybox',90); app=sh('docker run -d --rm --name drvtest -v /mnt/drives:/drives:ro,rslave busybox sleep 900')[0]==0; ok('an app runs before the first drive',app)
D={'name':'cloud','url':'http://127.0.0.1:8099','user':'me','password':'pw-123','path':'','access':'private','users':['flttest']}
c,r=api('POST','/drives-test',D); ok('test lists the top folder',c==200 and r=={'names':['readme.txt','other/','영화/'],'count':3} or c==200 and r['count']==3,r)
c,r=api('POST','/drives-test',{**D,'password':'no'}); ok('test: wrong password is said',c==409 and '비밀번호' in r,r)
c,r=api('POST','/drives-test',{**D,'path':'없는폴더'}); ok('test: no such folder is said',c==409 and '없습니다' in r,r)
c,r=api('POST','/drives-test',{**D,'url':'http://127.0.0.1:8098'}); ok('test: no server is said',c==409 and '연결할 수 없' in r,r)
c,r=api('POST','/drives-test',{**D,'url':'https://127.0.0.1'}); ok('test: unknown certificate is said',c==409 and '인증서' in r,r)
t=time.time(); c,r=api('POST','/drives',D); ok('saved (%.1f s)'%(time.time()-t),c==200,r)
ok('attached',until(lambda:drive()['state']=='connected'),drive()); ok('the password is not sent back','password' not in drive() and 'pw-123' not in json.dumps(drive()),drive())
f="'%s/영화/가족 여행/첫날 #1 100%%.mkv'"%M
ok('same content',sh('cmp %s "/run/cloud/영화/가족 여행/첫날 #1 100%%.mkv"'%f)[0]==0,sh('ls -la '+M))
d=open(f.strip("'"),'rb'); d.seek(20000000); e=open('/run/cloud/영화/가족 여행/첫날 #1 100%.mkv','rb'); e.seek(20000000); ok('reading in the middle (video)',d.read(1000)==e.read(1000)); d.close()
for what,cmd in {'make a file':'touch %s/x'%M,'delete':'rm -f %s/readme.txt'%M,'overwrite':"bash -c 'echo x > %s/readme.txt'"%M,'rename':'mv %s/readme.txt %s/y'%(M,M)}.items(): ok('read only: cannot '+what,sh(cmd)[0]!=0)
ok('the cloud is unchanged',open('/run/cloud/readme.txt').read()=='hi\n' and sorted(os.listdir('/run/cloud'))==['other','readme.txt','영화'])
ok('owner and mode for Windows and apps',sh('stat -c %%u:%%g:%%a %s/readme.txt'%M)[1]=='65534:100:644',sh('stat %s/readme.txt'%M))
ps=sh('ps axo args')[1]; ok('no password in the process list','pw-123' not in ps.replace('rclone serve webdav /run/cloud --addr 127.0.0.1:8099 --user me --pass pw-123',''))
ok('settings in RAM are private',sh('stat -c %a /run/openraid/drives/cloud.conf')[1]=='600'); ok('logs without the password','pw-123' not in sh('journalctl -b -u openraidd -u openraid-drive-cloud --no-pager')[1])
print('   rights:',sh("grep -E 'CapEff|NoNewPrivs|VmRSS' /proc/$(systemctl show -p MainPID --value openraid-drive-cloud)/status")[1].split(),flush=True)
# smb.conf
s=sh("testparm -s --section-name=cloud 2>/dev/null")[1]; ok('Samba: read only, the chosen user',('read only = Yes' in s or 'read only' not in s) and 'valid users = flttest' in s and 'write list' not in s,s)
c,r=api('POST','/shares',{'name':'Cloud','access':'public','users':[],'readUsers':[]}); ok("a share cannot take the drive's name",c==409,r)
# the app
pid=sh('systemctl show -p MainPID --value openraid-drive-cloud')[1]
if app: ok('an app sees the drive',sh('docker exec drvtest cat /drives/cloud/readme.txt')[1]=='hi')
# openraidd restarts: the mount stays
sh('systemctl restart openraidd'); until(lambda:sh('systemctl is-active openraidd')[0]==0); time.sleep(3)
ok('a restart of openraidd keeps the mount',until(lambda:(drive() or {}).get('state')=='connected') and sh('systemctl show -p MainPID --value openraid-drive-cloud')[1]==pid,drive())
# rclone dies
sh('kill -9 '+pid); time.sleep(2); t=time.time(); rc=sh('ls '+M,20); ok('after rclone died: gone, not empty',rc[0]==2,rc)
up=until(lambda:sh('ls %s/readme.txt'%M,10)[0]==0,50); ok('it comes back by itself (%d s)'%(time.time()-t),up)
if app: ok('the app sees it again without a restart',sh('docker exec drvtest cat /drives/cloud/readme.txt')[1]=='hi',sh('docker exec drvtest ls -la /drives'))
# the cloud does not answer
server(False); t=time.time(); rc=sh('ls %s/other'%M,90); took=time.time()-t
ok('cloud gone: an error, no hang, no empty folder (%.0f s)'%took,rc[0] not in (0,'TIMEOUT'),rc)
t=time.time(); c,_=api('GET','/drives'); a,_=api('GET','/shares'); ok('the web UI answers meanwhile (%.1f s)'%(time.time()-t),c==a==200 and time.time()-t<2)
ok('other shares go on',sh('systemctl is-active smbd')[1]=='active' and sh('ls /mnt/user',5)[0]==0)
c,r=api('POST','/drives/cloud/off'); c,r=api('POST','/drives/cloud/on'); ok('the card says it is down',until(lambda:drive()['state']=='down') and '연결할 수 없' in drive()['error'],drive())
server(True); t=time.time(); up=until(lambda:drive()['state']=='connected',75); ok('the cloud is back: seen by itself (%d s)'%(time.time()-t),up and sh('cat %s/readme.txt'%M)[1]=='hi',drive())
c,r=api('POST','/drives/cloud/off'); ok('switched off: folder gone',c==200 and drive()['state']=='off' and not os.path.exists(M) and 'cloud' not in sh('testparm -s 2>/dev/null | grep "^\\["')[1],os.path.exists(M))
api('POST','/drives/cloud/on'); ok('and on again',until(lambda:drive()['state']=='connected'),drive())
# the cloud takes the call and says nothing
sh('systemctl kill -s STOP fakecloud'); t=time.time(); rc=sh('cat %s/readme.txt'%M,110); took=time.time()-t
ok('a silent cloud: an error in the end (%.0f s)'%took,rc[0] not in (0,'TIMEOUT'),(rc,took)); t=time.time(); a,_=api('GET','/drives'); b,_=api('GET','/shares'); ok('the web UI answers meanwhile',a==b==200 and time.time()-t<2)
# the array stops while it is silent, and starts again
def array(op):
    c,p=api('POST','/storage/plans',{'op':op,'params':{}}); c,r=api('POST','/storage/plans/%s/apply'%p['id'],{'acknowledged':True}) if c in (200,201) else (c,p); return c,r
t=time.time(); r=array('stop'); up=until(lambda:sh('findmnt /mnt/user')[0]!=0,90); ok('the array stops with a silent drive (%.0f s)'%(time.time()-t),up and not os.path.exists(M) and drive()['state']=='off',(r,drive(),os.path.exists(M)))
sh('systemctl kill -s CONT fakecloud'); r=array('start'); ok('back with the array',until(lambda:drive()['state']=='connected',90) and sh('cat %s/readme.txt'%M,20)[1]=='hi',(r,drive()))
# changed address: the saved password must not follow
c,r=api('PUT','/drives/cloud',{**D,'url':'http://127.0.0.2:8099','password':''}); ok('no old password for another server',c==409,r)
c,r=api('PUT','/drives/cloud',{**D,'password':'','path':'영화/가족 여행'}); ok('only one folder of it',c==200 and until(lambda:drive()['state']=='connected') and os.listdir(M)==['첫날 #1 100%.mkv'],(r,drive()))
c,r=api('PUT','/drives/cloud',{**D,'password':''})
ok('ready for Windows',until(lambda:drive()['state']=='connected') and until(lambda:sh('ls %s/readme.txt'%M,10)[0]==0))
if app: sh('docker kill drvtest; docker rmi busybox')
sh('systemctl stop docker docker.socket')
# with an SSD pool (a small xfs file stands in for it)
if sh('findmnt /mnt/cache')[0]!=0:
    api('POST','/drives/cloud/off'); sh('mkdir -p /mnt/cache; truncate -s 1G /mnt/disk1/drvtest.img; mkfs.xfs -q /mnt/disk1/drvtest.img; mount -o loop /mnt/disk1/drvtest.img /mnt/cache')
    api('POST','/drives/cloud/on'); until(lambda:drive()['state']=='connected'); a=sh('cat %s | sha256sum'%f)[1]
    ok('SSD cache is used',int(sh('du -sk /mnt/cache/system/drive-cache/cloud | cut -f1')[1] or 0)>29000,sh('du -sk /mnt/cache/system/drive-cache/*'))
    server(False); ok('a file read before comes from the cache',sh('cat %s | sha256sum'%f)[1]==a); server(True)
    api('POST','/drives/cloud/off'); ok('the pool can be unmounted after',sh('umount /mnt/cache')[0]==0,sh('fuser -vm /mnt/cache')); sh('rm -f /mnt/disk1/drvtest.img; rmdir /mnt/cache'); api('POST','/drives/cloud/on'); until(lambda:drive()['state']=='connected')
P
python3 /run/t.py
V
# From Windows, as the chosen user.
vps "\$n='\\\\$IP\\cloud'; net use \$n /delete /y 2>\$null|Out-Null; net use \$n /user:flttest $PW 2>&1|Out-Null; if((Get-Content \"\$n\\readme.txt\") -eq 'hi'){'   ok: Windows reads'}else{'   FAIL: Windows reads'}; \$h=(Get-ChildItem \"\$n\" -Recurse -File -Filter *.mkv|Select -First 1); if(\$h.Length -eq 30000000 -and (Get-FileHash -LiteralPath \$h.FullName).Hash){'   ok: Windows reads the video: '+\$h.Name}else{'   FAIL: video'}; try{Set-Content \"\$n\\w.txt\" x -EA Stop;'   FAIL: Windows wrote'}catch{'   ok: Windows cannot write'}; try{Remove-Item \"\$n\\readme.txt\" -EA Stop;'   FAIL: Windows deleted'}catch{'   ok: Windows cannot delete'}; net use \$n /delete /y|Out-Null" | tee -a "$TMP/out"
vm <<'V' | tee -a "$TMP/out"
cat > /run/t2.py <<'P'
exec(open('/run/t.py').read().split("sh(\"rm -rf /run/cloud;")[0])
pid=sh('systemctl show -p MainPID --value openraid-drive-cloud')[1]
c,r=api('DELETE','/drives/cloud'); ok('deleted: nothing left',c==200 and api('GET','/drives')[1]==[] and not os.path.exists(M) and not glob.glob('/boot/config/drives/*') and not glob.glob('/run/openraid/drives/*') and not os.path.exists('/mnt/cache/system/drive-cache/cloud') and not os.path.exists('/proc/'+pid),(c,r,glob.glob('/run/openraid/drives/*')))
ok('the cloud still has its files',len(os.listdir('/run/cloud'))==3)
ok('no failed units',sh('systemctl --failed --no-legend')[1]=='',sh('systemctl --failed --no-legend'))
P
python3 /run/t2.py; rm -rf /run/t.py /run/t2.py /run/cloud
V
! grep -q "FAIL" "$TMP/out" && echo "===== all ok"
