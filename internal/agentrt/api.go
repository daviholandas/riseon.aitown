package agentrt

import (
 "bytes"
 "context"
 "encoding/json"
 "errors"
 "io"
 "net/http"
 "os"
 "strings"
 "time"
)
const maxBody = 6*120*1024+1024

func decodeBody(w http.ResponseWriter,req *http.Request,limit int64,dst any) error {
 if !strings.HasPrefix(req.Header.Get("Content-Type"),"application/json") { return errors.New("content type must be application/json") }
 b,err:=io.ReadAll(http.MaxBytesReader(w,req.Body,limit)); if err!=nil || len(b)==0 { return errors.New("invalid body size") }
 d:=json.NewDecoder(bytes.NewReader(b)); d.DisallowUnknownFields(); if err=d.Decode(dst); err!=nil { return err }; if d.Decode(new(any))!=io.EOF { return errors.New("trailing JSON") }; return nil
}
func reply(w http.ResponseWriter,status int,v any) { w.Header().Set("Content-Type","application/json"); w.WriteHeader(status); _=json.NewEncoder(w).Encode(v) }
func problem(w http.ResponseWriter,status int,msg string) { reply(w,status,map[string]string{"error":msg}) }

func (r *Runtime) ServeHTTP(w http.ResponseWriter,req *http.Request) {
 if req.URL.Path=="/healthz" && req.Method==http.MethodGet { reply(w,200,map[string]string{"status":"ok"}); return }
 if req.URL.Path=="/runs" && req.Method==http.MethodPost { r.postRun(w,req); return }
 if req.URL.Path=="/clis" && req.Method==http.MethodGet { r.listCLIs(w,req); return }
 p:=strings.Split(strings.Trim(req.URL.Path,"/"),"/")
 if len(p)==3 && p[0]=="clis" && p[2]=="check" && req.Method==http.MethodPost { r.checkCLI(w,req,CLI(p[1])); return }
 if len(p)<2 || len(p)>3 || p[0]!="runs" || !runIDPattern.MatchString(p[1]) { http.NotFound(w,req); return }
 id:=p[1]
 if len(p)==2 {
  switch req.Method { case http.MethodGet: r.getRun(w,id); case http.MethodDelete: r.stopRun(w,id); default: w.WriteHeader(405) }; return
 }
 switch p[2] {
 case "trace": if req.Method==http.MethodGet { r.getTrace(w,id); return }
 case "messages": if req.Method==http.MethodGet { r.getMessages(w,id); return }; if req.Method==http.MethodPost { r.postMessage(w,req,id); return }
 }
 http.NotFound(w,req)
}
func (r *Runtime) postRun(w http.ResponseWriter,req *http.Request) {
 var in runRequest
 if decodeBody(w,req,maxBody,&in)!=nil || !runIDPattern.MatchString(in.ID) || (in.Role!=Lead && in.Role!=Engineer && in.Role!=Reviewer) || in.CLI=="" || strings.TrimSpace(in.Prompt)=="" || strings.ContainsRune(in.Prompt,0) || len(in.Prompt)>120*1024 || len(in.Model)>512 || in.TokenLimit<0 || in.TokenLimit>1e12 || in.TimeoutSeconds<0 || in.TimeoutSeconds>86400 || in.MemoryMB<0 { problem(w,400,"invalid run request or role profile unavailable"); return }
 connector,ok:=r.cfg.Connectors[in.CLI]; host:=r.cfg.Hosts[in.CLI]; if !ok || connector==nil || host==nil { problem(w,400,"unknown CLI"); return }
 ctx,cancel:=context.WithTimeout(req.Context(),5*time.Second); state,err:=host.Login(ctx); cancel(); if err!=nil || !state.SignedIn || state.Version=="" { problem(w,503,"CLI login unavailable"); return }
 r.mu.Lock(); defer r.mu.Unlock()
 if r.draining || r.recovering { problem(w,503,"runtime unavailable"); return }
 old,err:=r.store.load(in.ID)
 if err==nil { if old.Fingerprint!=fingerprint(in) { problem(w,409,"run id already used"); return }; reply(w,200,old.Result); return }
 if !errors.Is(err,os.ErrNotExist) { problem(w,503,"receipt unavailable"); return }
 c:=r.checks[checkKey(in.CLI,state.Version,in.Model)]; if !c.OK { problem(w,503,"CLI has not passed its check for this version and model"); return }
 if (r.cfg.MaxRuns>0 && len(r.active)>=r.cfg.MaxRuns) || (r.cfg.CLIMaxRuns[in.CLI]>0 && r.busy[in.CLI]>=r.cfg.CLIMaxRuns[in.CLI]) { problem(w,429,"no free slot"); return }
 rec:=runRecord{Fingerprint:fingerprint(in),Result:receipt{State:"running",CLI:in.CLI}}
 if err=r.store.save(in.ID,rec); err!=nil { problem(w,503,"receipt unavailable"); return }
 ctxRun,cancelRun:=context.WithCancel(context.Background()); a:=&activeRun{req:in,record:rec,cancel:cancelRun,trace:tracePayload{Live:true,Available:true,Steps:[]traceStep{}}}; r.active[in.ID]=a; r.busy[in.CLI]++; r.wg.Add(1)
 go r.execute(ctxRun,a,connector,host)
 reply(w,202,rec.Result)
}
func (r *Runtime) getRun(w http.ResponseWriter,id string) { r.mu.Lock(); defer r.mu.Unlock(); rec,err:=r.store.load(id); if err!=nil { if errors.Is(err,os.ErrNotExist) { http.NotFound(w,nil) } else { problem(w,503,"receipt unavailable") }; return }; reply(w,200,rec.Result) }
func (r *Runtime) stopRun(w http.ResponseWriter,id string) { r.mu.Lock(); defer r.mu.Unlock(); rec,err:=r.store.load(id); if err!=nil { problem(w,404,"run not found"); return }; if a:=r.active[id]; a!=nil { a.cancel() }; reply(w,200,rec.Result) }
