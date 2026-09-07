#!/usr/bin/env python3
"""Run both HTTP implementations against disposable synthetic databases."""
import json, os, pathlib, re, select, subprocess, tempfile, time
ROOT = pathlib.Path(__file__).resolve().parents[2]
env = {k:v for k,v in os.environ.items() if not re.match(r'^(SEDGE_|OSS_|COS_|AWS_|CF_|CLOUDFLARE_|EDGEONE_|TENCENT_|TRUST_PROXY|ALLOWED_ORIGINS)',k)}
env['NODE_ENV']='test'
with tempfile.TemporaryDirectory(prefix='sedge-full-http-') as temporary:
    scratch=pathlib.Path(temporary)
    binary=scratch/'sedge'
    subprocess.run(['go','build','-o',str(binary),'./cmd/sedge'],cwd=ROOT/'apps/core-go',env=env,check=True)
    db=scratch/'candidate.sqlite'
    subprocess.run(['npx','tsx','tools/migration/http-differential.ts','--prepare',str(db)],cwd=ROOT,env=env,stdout=subprocess.DEVNULL,check=True)
    env['SEDGE_DB']=str(db)
    env['SEDGE_DATA_DIR']=str(scratch/'data')
    log=open(scratch/'candidate.stderr','w+')
    core=subprocess.Popen([str(binary),'serve','--listen','127.0.0.1:0'],cwd=ROOT,env=env,stdout=subprocess.PIPE,stderr=log,text=True)
    try:
        deadline=time.monotonic()+30
        address=None
        while time.monotonic()<deadline:
            if core.poll() is not None:
                log.seek(0);raise RuntimeError('candidate startup failed: '+log.read())
            if select.select([core.stdout],[],[],0.2)[0]:
                line=core.stdout.readline()
                value=json.loads(line)
                if value.get('event')=='server_listening':address=value['address'];break
        if not address:raise RuntimeError('candidate did not start')
        env['SEDGE_TEST_BASE_URL']='http://'+address
        report=ROOT/'.local/go-migration/http-differential.json'
        report.parent.mkdir(parents=True,exist_ok=True)
        env['SEDGE_TEST_REPORT']=str(report)
        subprocess.run(['npx','tsx','tools/migration/http-differential.ts'],cwd=ROOT,env=env,check=True)
    finally:
        core.terminate()
        try:core.wait(timeout=20)
        except subprocess.TimeoutExpired:core.kill();core.wait()
        log.close()
