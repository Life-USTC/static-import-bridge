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
 reports={}
 def instrument(loader):
  markers=[
   ("const snapshotPath = await materialize","materialize"),
   ("const metadata = snapshot.metadata();","validation"),
   ("const scope = JSON.stringify","compare"),
   ("const { campuses, roomTypes","rooms"),
   ("const semesters = loadSemesters","references"),
   ("const { teachers, catalogTeacher","teachers"),
   ("const sections = loadSections","sections"),
   ("const { scheduleGroups, schedules","schedules"),
   ("const examSemesterJwIds = new Set","exams"),
   ("const officialProfiles = loadCatalogProfiles","profiles"),
   ("officialProfiles = loadCatalogProfiles","profiles"),
   ("const onlyCourses = officialCourseBuilds","profile_digest"),
   ("academic = snapshot.fingerprint(full.reference.inputs)","input_digest"),
   ("const groupDigests = semesterImportDigests","semester_digest"),
   ('groupDigests.set(\n    "official-profiles"',"profile_digest"),
   ("const relatedCatalog = loadRelatedCatalog","related"),
   ("const youngEvents = loadYoungEvents","young"),
   ("const runInTransaction =","postgres"),
   ("await step(async function syncSchedules","postgres_schedules"),
   ("const sectionMap = await step","postgres_sections"),
   ("const profileStats = await step","postgres_profiles"),
   ("const scheduleGroupMap = await step","postgres_relations"),
   ("const examMap = await step","postgres_finish")]
  for f in ["import.ts","academic-plan.ts","manifest-import.ts"]:
   file=loader/f
   if not file.exists(): continue
   src=file.read_text()
   for token,label in markers:
    if token=="officialProfiles = loadCatalogProfiles" and "const officialProfiles = loadCatalogProfiles" in src: continue
    if f=="import.ts" and token.startswith("const examSemester") and (loader/"academic-plan.ts").exists():continue
    src=src.replace("  "+token, "  benchMark('"+label+"');\n  "+token,1)
   file.write_text('import {appendFileSync as benchWrite} from "node:fs";\nfunction benchMark(name: string) {benchWrite("/data/bench-phase", Date.now()+" "+name+"\\n");}\n'+src)
 def sample(pid,values,stop):
  while not stop.is_set():
   try:values.append((time.time()*1000,int(pathlib.Path("/proc/"+str(pid)+"/status").read_text().split("VmRSS:")[1].split()[0])))
   except (FileNotFoundError,IndexError):pass
   stop.wait(.05)
 def phase_report(queue,start,samples):
  end=time.time()*1000
  phases=[(start,"delivery")]
  for l in (queue/"bench-phase").read_text().splitlines():
   t,k=l.split()
   if float(t)>=start:phases.append((float(t),k))
  phases.append((end,"end"))
  print("PHASES",[(k,round((b-a)/1000,2),round(max([v for t,v in samples if a<=t<b] or [0])/1024)) for (a,k),(b,_) in zip(phases,phases[1:])],flush=True)
 for variant in ["before","after"]:
  loader=root/("src-"+variant);shutil.copytree(pathlib.Path(".baseline" if variant=="before" else ".")/"src/static-loader",loader);instrument(loader)
  manifest=json.loads(json.dumps(original_manifest))
  shutil.copyfile(original,archive)
  with gzip.open(original,"rb") as r,snapshot.open("wb") as f: shutil.copyfileobj(r,f)
  queue=root/variant;queue.mkdir(mode=0o777);queue.chmod(0o777)
  db=sqlite3.connect(queue/"queue.sqlite",timeout=30)
  db.execute("""CREATE TABLE deliveries(id TEXT PRIMARY KEY, manifest_url TEXT NOT NULL,snapshot_sha256 TEXT NOT NULL,generated_at TEXT NOT NULL,status TEXT NOT NULL,attempts INTEGER NOT NULL DEFAULT 0,next_attempt_at REAL NOT NULL DEFAULT 0,last_error TEXT NOT NULL DEFAULT '',report_json TEXT NOT NULL DEFAULT '',created_at REAL NOT NULL,updated_at REAL NOT NULL)""");db.commit();(queue/"queue.sqlite").chmod(0o666)
  name="bridge-scale"
  try:
   for i in range(3):
    if i:
     ts=(baseline+datetime.timedelta(seconds=i)).isoformat()
     with sqlite3.connect(snapshot) as source: source.execute("UPDATE metadata SET value=? WHERE key='generated_at'",(ts,))
     if i==2:
      with sqlite3.connect(snapshot) as source:
       source.execute('UPDATE jw_ws_schedule_table_datum_result_scheduleList SET periods=COALESCE(periods,0)+10 WHERE store_id=(SELECT MIN(store_id) FROM jw_ws_schedule_table_datum_result_scheduleList WHERE periods IS NOT NULL)')
     manifest["generatedAt"]=ts
     with snapshot.open("rb") as r,gzip.open(archive,"wb",compresslevel=1) as f: shutil.copyfileobj(r,f)
    for k,p in [("snapshot",snapshot),("compressedSnapshot",archive)]: manifest[k].update(sha256=digest(p),size=p.stat().st_size)
    manifest["compressedSnapshot"]["url"]="snapshot.gz"
    begin=time.time()*1000;start=time.monotonic()
    db.execute("INSERT INTO deliveries(id,manifest_url,snapshot_sha256,generated_at,status,created_at,updated_at) VALUES(?,?,?,?,'pending',1,1)",(str(i),origin+"/snapshot-manifest.json",manifest["snapshot"]["sha256"],manifest["generatedAt"]));db.commit()
    if not i:
     subprocess.run(["docker","run","-d","--name",name,"--network","host","-v",str(loader)+":/app/src/static-loader:ro","--memory","2500m","--memory-swap","2500m","-v",str(queue)+":/data","-e","DATABASE_URL="+os.environ["IMPORTER_DATABASE_URL"].rsplit("/",1)[0]+"/perf_"+variant,"-e","STATIC_SNAPSHOT_MANIFEST_URL="+origin+"/snapshot-manifest.json","-e","APP_PUBLIC_ORIGIN="+origin,"-e","EDGE_CACHE_PURGE_SECRET=fixture","life-ustc-static-import:ci"],check=True)
    pid=int(subprocess.check_output(["docker","inspect","-f","{{.State.Pid}}",name]))
    samples=[];stop=threading.Event();sampler=threading.Thread(target=sample,args=(pid,samples,stop),daemon=True);sampler.start()
    end=time.monotonic()+2700
    while time.monotonic()<end:
     status,error,report=db.execute("SELECT status,last_error,report_json FROM deliveries WHERE id=?",(str(i),)).fetchone()
     if status=="succeeded":break
     if error or subprocess.check_output(["docker","inspect","-f","{{.State.Running}}",name],text=True).strip()!="true":raise RuntimeError(str((status,error)))
     time.sleep(2)
    else: raise TimeoutError()
    stop.set();sampler.join();phase_report(queue,begin,samples)
    parsed=json.loads(report);assert parsed["outcome"]=="committed"
    reports[variant,i]=[parsed.get(k) for k in ("snapshot","sourceAvailability","plannedRecordCounts","databaseRecordCounts","reconciliation")]
    if variant=="after":assert reports["before",i]==reports["after",i],("report mismatch",i)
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
  """SELECT s."jwId",t."jwId",a.role,a.period,a."weekIndices",a."weekIndicesMsg",lt."jwId",title."jwId"
     FROM "TeacherAssignment" a JOIN "Section" s ON s.id=a."sectionId"
     JOIN "Teacher" t ON t.id=a."teacherId"
     LEFT JOIN "TeacherLessonType" lt ON lt.id=a."teacherLessonTypeId"
     LEFT JOIN "TeacherTitle" title ON title.id=a."teacherTitleId" ORDER BY 1,2 """,

  """SELECT (to_jsonb(e) - 'id' - 'organizerId' - 'createdAt') || jsonb_build_object('normalizedOrganizer', o."normalizedName") FROM "YoungEvent" e LEFT JOIN "YoungOrganizer" o ON o.id=e."organizerId" ORDER BY e."youngId" """,

  """SELECT to_jsonb(d) - 'id' FROM "Department" d ORDER BY d."jwId" NULLS LAST, d.code, d."nameCn" """,
  """SELECT s."jwId",t."jwId",st."retiredAt" IS NOT NULL FROM "SectionTeacher" st JOIN "Section" s ON s.id=st."sectionId" JOIN "Teacher" t ON t.id=st."teacherId" ORDER BY 1,2 """,
  """SELECT * FROM "YoungEventOrganizationSource" ORDER BY "eventId",role,"sourceId" """,
  """SELECT * FROM "YoungEventOrganizationMember" ORDER BY "eventId",role,"organizationSourceId" """,
  """SELECT * FROM "YoungOrganization" ORDER BY "sourceId" """,

  """SELECT to_jsonb(c) - 'id' FROM "Course" c ORDER BY c."jwId" """,
  """SELECT to_jsonb(s) - 'id' FROM "Section" s ORDER BY s."jwId" """,
  """SELECT to_jsonb(e) - 'id' FROM "Exam" e ORDER BY e."jwId" """,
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
