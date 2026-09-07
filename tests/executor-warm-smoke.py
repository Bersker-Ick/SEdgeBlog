import json,hashlib,subprocess,tempfile,time,os,shutil
root=tempfile.mkdtemp(prefix='sedge-warm-smoke-')
name='sedge-warm-smoke-'+os.path.basename(root)
image=subprocess.check_output(['docker','image','inspect','sedge-executor:migration-v2','--format','{{.Id}}'],text=True).strip()
try:
 subprocess.run(['docker','run','-d','--name',name,'--network','none','--read-only','--cap-drop','ALL','--security-opt','no-new-privileges','--memory','384m','--pids-limit','128','--tmpfs','/work:rw,nosuid,nodev,size=134217728,uid=1000,gid=1000','--tmpfs','/tmp:rw,nosuid,nodev,size=67108864,uid=1000,gid=1000','-e','SEDGE_EXECUTOR_MODE=warm',image],check=True,stdout=subprocess.DEVNULL)
 def bridge(value,body=b''):
  return subprocess.run(['docker','exec','-i',name,'node','--import','tsx','tools/executor-warm-bridge.ts'],input=json.dumps(value).encode()+b'\n'+body,capture_output=True)
 for i in range(30):
  health=bridge({'action':'health'})
  if health.returncode==0: break
  time.sleep(.2)
 assert health.returncode==0,health.stderr
 data=json.dumps({'format':'markdown','body':'# 热实例\n\n$x^2$\n\n<script>alert(1)</script>'},ensure_ascii=False).encode()
 manifest={'schemaVersion':2,'kind':'render','files':[{'name':'render.json','size':len(data),'sha256':hashlib.sha256(data).hexdigest()}]}
 blob=json.dumps(manifest).encode()+b'\n'+data
 identity={'executionKey':hashlib.sha256(b'warm-smoke').hexdigest(),'inputDigest':hashlib.sha256(blob).hexdigest()}
 first=bridge({'action':'execute',**identity},blob);assert first.returncode==0,first.stderr
 second=bridge({'action':'execute',**identity},blob);assert second.returncode==0,second.stderr
 assert first.stdout==second.stdout
 header,body=first.stdout.split(b'\n',1);h=json.loads(header);assert h['size']==len(body) and h['sha256']==hashlib.sha256(body).hexdigest()
 result=json.loads(body);assert result['toc'][0]['text']=='热实例' and 'katex' in result['html'] and '<script' not in result['html']
 ack=bridge({'action':'acknowledge',**identity});assert ack.returncode==0,ack.stderr
 replay=bridge({'action':'execute',**identity},blob);assert replay.returncode!=0
 print(json.dumps({'passed':True,'image':image,'bytes':len(body),'repeatedIdentical':True,'ackPreventsReplay':True}))
finally:
 subprocess.run(['docker','rm','-f',name],stdout=subprocess.DEVNULL,stderr=subprocess.DEVNULL)
 shutil.rmtree(root)
