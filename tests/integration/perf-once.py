import sqlite3, gzip, urllib.request, hashlib, json, pathlib, sys, datetime, time, threading, http.server, subprocess, shutil, os
from urllib.parse import urljoin
from tempfile import TemporaryDirectory
url="https://static.life-ustc.tiankaima.dev/snapshot-manifest.json"
manifest=json.load(urllib.request.urlopen(url,timeout=120))
with TemporaryDirectory() as tmp:
 root=pathlib.Path(tmp); snapshot=root/"snapshot.sqlite"; archive=root/"snapshot.gz"
 with urllib.request.urlopen(urljoin(url,manifest["compressedSnapshot"]["url"]),timeout=120) as r,archive.open("wb") as f: shutil.copyfileobj(r,f)
 def digest(p):
  with p.open("rb") as f: return hashlib.file_digest(f,"sha256").hexdigest()
 assert digest(archive)==manifest["compressedSnapshot"]["sha256"]
 with gzip.open(archive,"rb") as r,snapshot.open("wb") as f: shutil.copyfileobj(r,f)
 assert digest(snapshot)==manifest["snapshot"]["sha256"]
 baseline=datetime.datetime.fromisoformat(manifest["generatedAt"].replace("Z","+00:00"))
 class Handler(http.server.BaseHTTPRequestHandler):
  def log_message(self,*args): pass
  def do_GET(self):
   if self.path=="/snapshot-manifest.json": body=json.dumps(manifest).encode(); self.send_response(200);self.end_headers();self.wfile.write(body)
   elif self.path=="/snapshot.gz":
    self.send_response(200);self.send_header("Content-Length",str(archive.stat().st_size));self.end_headers()
    with archive.open("rb") as f: shutil.copyfileobj(f,self.wfile)
   else: self.send_error(404)
  def do_POST(self):
   if self.path!="/_internal/edge-cache/purge":return self.send_error(404)
   self.send_response(200);self.end_headers();self.wfile.write(b'{"purged":["catalog"]}')
 server=http.server.ThreadingHTTPServer(("127.0.0.1",0),Handler)
 threading.Thread(target=server.serve_forever,daemon=True).start()
 origin=f"http://127.0.0.1:{server.server_port}"
 original_manifest=json.loads(json.dumps(manifest))
 original=root/"original.gz"
 shutil.copyfile(archive,original)
 for variant in ["before","after"]:
  manifest=json.loads(json.dumps(original_manifest))
  shutil.copyfile(original,archive)
  with gzip.open(original,"rb") as r,snapshot.open("wb") as f: shutil.copyfileobj(r,f)
  queue=root/variant;queue.mkdir(mode=0o777);queue.chmod(0o777)
  db=sqlite3.connect(queue/"queue.sqlite",timeout=30)
  db.execute("""CREATE TABLE deliveries(id TEXT PRIMARY KEY, manifest_url TEXT NOT NULL,snapshot_sha256 TEXT NOT NULL,generated_at TEXT NOT NULL,status TEXT NOT NULL,attempts INTEGER NOT NULL DEFAULT 0,next_attempt_at REAL NOT NULL DEFAULT 0,last_error TEXT NOT NULL DEFAULT '',report_json TEXT NOT NULL DEFAULT '',created_at REAL NOT NULL,updated_at REAL NOT NULL)""");db.commit();(queue/"queue.sqlite").chmod(0o666)
  name="bridge-scale"
  try:
   for i in range(2):
    if i:
     ts=(baseline+datetime.timedelta(seconds=i)).isoformat()
     with sqlite3.connect(snapshot) as source: source.execute("UPDATE metadata SET value=? WHERE key='generated_at'",(ts,))
     manifest["generatedAt"]=ts
     with snapshot.open("rb") as r,gzip.open(archive,"wb",compresslevel=1) as f: shutil.copyfileobj(r,f)
    for k,p in [("snapshot",snapshot),("compressedSnapshot",archive)]: manifest[k].update(sha256=digest(p),size=p.stat().st_size)
    manifest["compressedSnapshot"]["url"]="snapshot.gz"
    start=time.monotonic()
    db.execute("INSERT INTO deliveries(id,manifest_url,snapshot_sha256,generated_at,status,created_at,updated_at) VALUES(?,?,?,?,'pending',1,1)",(str(i),origin+"/snapshot-manifest.json",manifest["snapshot"]["sha256"],manifest["generatedAt"]));db.commit()
    if not i:
     subprocess.run(["docker","run","-d","--name",name,"--network","host",*(["-v",str(pathlib.Path(".baseline/src/static-loader").resolve())+":/app/src/static-loader:ro","-v",str(pathlib.Path(".baseline/src/runtime").resolve())+":/app/src/runtime:ro"] if variant=="before" else []),"--memory","2500m","--memory-swap","2500m","-v",str(queue)+":/data","-e","DATABASE_URL="+os.environ["IMPORTER_DATABASE_URL"].rsplit("/",1)[0]+"/perf_"+variant,"-e","STATIC_SNAPSHOT_MANIFEST_URL="+origin+"/snapshot-manifest.json","-e","APP_PUBLIC_ORIGIN="+origin,"-e","EDGE_CACHE_PURGE_SECRET=fixture","life-ustc-static-import:ci"],check=True)
    end=time.monotonic()+2700
    while time.monotonic()<end:
     status,error,report=db.execute("SELECT status,last_error,report_json FROM deliveries WHERE id=?",(str(i),)).fetchone()
     if status=="succeeded":break
     if error or subprocess.check_output(["docker","inspect","-f","{{.State.Running}}",name],text=True).strip()!="true":raise RuntimeError(str((status,error)))
     time.sleep(2)
    else: raise TimeoutError()
    assert json.loads(report)["outcome"]=="committed"
    rss=subprocess.check_output(["docker","exec",name,"sh","-c","grep -E 'VmRSS|VmHWM' /proc/1/status"],text=True)
    cpu=int(subprocess.check_output(["docker","exec",name,"sh","-c","awk '/usage_usec/ {print $2}' /sys/fs/cgroup/cpu.stat"],text=True))
    print("BENCH",variant,"wall_s",round(time.monotonic()-start,1),"cpu_s",round((cpu-(last_cpu if i else 0))/1e6,1),i,"snapshot bytes",snapshot.stat().st_size,rss,flush=True)
    last_cpu=cpu
   print(subprocess.check_output(["docker","logs",name],text=True)[-17000:],flush=True)
  except:
   subprocess.run(["docker","logs","--tail","35",name]);raise
  finally:subprocess.run(["docker","rm","-f",name])
 # Compare business keys independently of database-assigned surrogate IDs.
 for query in [
  """SELECT id,"snapshotSha256" FROM "StaticImportState" WHERE id LIKE 'semester:%' OR id='section-page-core' ORDER BY id""",
  """SELECT cs."jwId",sg."jwId",r."jwId",s.date,s.weekday,s.periods,s."startTime",s."endTime",s.experiment,s."customPlace",s."lessonType",s."weekIndex",s."exerciseClass",s."startUnit",s."endUnit",t."jwId",p.periods,p."exerciseClass" FROM "Schedule" s JOIN "Section" cs ON cs.id=s."sectionId" JOIN "ScheduleGroup" sg ON sg.id=s."scheduleGroupId" LEFT JOIN "Room" r ON r.id=s."roomId" LEFT JOIN "_ScheduleTeachers" p ON p."A"=s.id LEFT JOIN "Teacher" t ON t.id=p."B" ORDER BY 1,2,3,4,5,6,7,8,9,10,11,12,13,14,15,16,17,18"""
 ]:
  hashes=[]
  for variant in ["before","after"]:
   with subprocess.Popen(["psql",os.environ["OWNER_DATABASE_URL"].rsplit("/",1)[0]+"/perf_"+variant,"-XAt","-v","ON_ERROR_STOP=1","-c","COPY ("+query+") TO STDOUT"],stdout=subprocess.PIPE) as p:
    hashes.append(hashlib.file_digest(p.stdout,"sha256").hexdigest())
    assert p.wait()==0
  print("VERIFY",hashes,flush=True)
  assert hashes[0]==hashes[1]
