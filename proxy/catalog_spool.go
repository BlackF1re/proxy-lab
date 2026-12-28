package proxies

import (
 "bufio"
 "bytes"
 "context"
 "encoding/json"
 "errors"
 "io"
 "os"
 "regexp"
 "strings"

 "github.com/BlackF1re/proxy-lab/config"
 "github.com/metacubex/mihomo/common/convert"
 "gopkg.in/yaml.v3"
)

var catalogURIScheme=regexp.MustCompile("^[a-zA-Z][a-zA-Z0-9+.-]*://")
var errComplexCatalog=errors.New("requires full document parser")
var errCatalogSpoolLimit=errors.New("catalog spool exceeds size limit")

// Parse common line-based URI subscriptions and standalone block YAML lists
// one node at a time. Complex YAML is handled by the canonical parser;
// never infer an empty snapshot from an ambiguous document.
func spoolCatalogSource(ctx context.Context,dir string,data []byte,windows ...*LabSourceWindow)(path string,count int,partial,handled bool,err error){
 var window *LabSourceWindow
 if len(windows)>0{window=windows[0]}
 return spoolNodes(ctx,dir,data,nil,window)
}
func spoolNodes(ctx context.Context,dir string,data []byte,stream io.Reader,window *LabSourceWindow)(path string,count int,partial,handled bool,err error){
 ordinal:=0
 if window!=nil{window.NextOffset=0;partial=window.Offset>0}
 file,e:=os.CreateTemp(dir,"nodes-")
 if e!=nil{return "",0,false,false,e}
 filename:=file.Name()
 keep:=false
 defer func(){
  _=file.Close()
  if !keep{_ = os.Remove(filename)}
 }()
 writer:=bufio.NewWriterSize(file,32<<10)
 limit:=int64(32<<20)
 if os.Getenv("PROXY_LAB_STORAGE_MANAGED")=="1"{limit=2<<20}
 if window!=nil&&window.MaxBytes>0{limit=min(limit,int64(window.MaxBytes))}
 bounded:=&catalogSpoolWriter{w:writer,limit:limit}
 encoder:=json.NewEncoder(bounded)
 writeNode:=func(node map[string]any,uri bool)error{
  if e:=ctx.Err();e!=nil{return e}
  if t,ok:=node["type"].(string);!ok||strings.TrimSpace(t)==""{partial=true;return nil}
  if !ProtocolAllowed(ctx,node){return nil}
  NormalizeProtocol(node)
  if server,ok:=node["server"].(string);!ok||strings.TrimSpace(server)==""{partial=true;return nil}
  if uri{normalizeConvertedURI(node)}
  if stream==nil&&!uri&&config.GlobalConfig.SubUrlsGetUA==config.DefaultSubscriptionUserAgent&&needsRealitySubscriptionVariant([]any{node}){return errComplexCatalog}
  enableEncryptedReality(node)
  if t,ok:=node["type"].(string);ok{
   if t=="hysteria2"||t=="hy2"{if v,ok:=node["obfs_password"];ok{node["obfs-password"]=v;delete(node,"obfs_password")}}
  }
  if window!=nil{
   pos:=ordinal;ordinal++
   if pos<window.Offset{return nil}
   if window.MaxRows>0&&count>=window.MaxRows{window.NextOffset=pos;return errCatalogSpoolLimit}
   if e:=encoder.Encode(node);e!=nil{
    if errors.Is(e,errCatalogSpoolLimit){
     window.NextOffset=pos
     // Oversized individual entry: advance past it rather than retrying
     // the very same entry indefinitely.
     if count==0{window.NextOffset=pos+1}
    }
    return e
   }
  }else if e:=encoder.Encode(node);e!=nil{return e}
  count++
  return nil
 }
 if stream!=nil{
  e:=walkCatalogStream(ctx,stream,writeNode)
  if errors.Is(e,errCatalogSpoolLimit){partial=true}else if e!=nil{return "",0,false,false,e}
  if count==0 && (window==nil||window.Offset==0) {return "",0,false,false,errComplexCatalog}
  handled=true
 }else{
 decoded:=bytes.TrimPrefix(convert.DecodeBase64(data),[]byte{0xef,0xbb,0xbf})
 first:=[]byte(nil)
 for rest:=decoded;len(rest)>0;{
  line,next,_:=bytes.Cut(rest,[]byte{'\n'})
  rest=next
  line=bytes.TrimSpace(line)
  if len(line)==0||line[0]=='#'{continue}
  first=line;break
 }
 if catalogURIScheme.Match(first){
  handled=true
 uriLoop:
  for rest:=decoded;len(rest)>0;{
   if e:=ctx.Err();e!=nil{return "",0,false,false,e}
   line,next,_:=bytes.Cut(rest,[]byte{'\n'})
   rest=next
   line=bytes.TrimSpace(line)
   if len(line)==0||line[0]=='#'{continue}
   if !catalogURIScheme.Match(line)||len(line)>256<<10{partial=true;continue}
   nodes,e:=convert.ConvertsV2Ray(line)
   if e!=nil||len(nodes)==0{partial=true;continue}
   for _,node:=range nodes{if e:=writeNode(node,true);e!=nil{
    if errors.Is(e,errCatalogSpoolLimit){partial=true;break uriLoop}
    return "",0,false,false,e
   }}
  }
 }else{
  e:=walkCatalogYAML(ctx,data,func(node map[string]any)error{return writeNode(node,false)})
  if errors.Is(e,errComplexCatalog){return "",0,false,false,nil}
  if errors.Is(e,errCatalogSpoolLimit){partial=true}else if e!=nil{return "",0,false,false,e}
  handled=true
 }
 }
 if e:=writer.Flush();e!=nil{return "",0,false,false,e}
 if e:=file.Close();e!=nil{return "",0,false,false,e}
 keep=true
 return filename,count,partial,handled,nil
}

// Recognize a single top-level "proxies:" block, with a consistent sequence
// indentation. Every item is independently decoded by yaml.v3. Anchors
// crossing item boundaries, other root keys and ambiguous structures fall
// back to the full parser rather than producing a destructive partial result.
func walkCatalogYAML(ctx context.Context,data []byte,yield func(map[string]any)error)error{
 data=bytes.TrimPrefix(data,[]byte{0xef,0xbb,0xbf})
 header:=false
 indent:=-1
 start:=-1
 flush:=func(end int)error{
  if start<0{return errComplexCatalog}
  chunk:=data[start:end]
  if len(chunk)>256<<10{return errComplexCatalog}
  var nodes []map[string]any
  if e:=yaml.Unmarshal(chunk,&nodes);e!=nil||len(nodes)!=1||nodes[0]==nil{return errComplexCatalog}
  return yield(nodes[0])
 }
 for pos:=0;pos<len(data);{
  if e:=ctx.Err();e!=nil{return e}
  line,_,found:=bytes.Cut(data[pos:],[]byte{'\n'})
  current:=pos
  pos+=len(line)
  if found{pos++}
  line=bytes.TrimSuffix(line,[]byte{'\r'})
  trimmed:=bytes.TrimSpace(line)
  if len(trimmed)==0||trimmed[0]=='#'{continue}
  if !header{
   if bytes.Equal(trimmed,[]byte("---")){continue}
   if len(line)==0||line[0]!='p'||!(bytes.Equal(trimmed,[]byte("proxies:"))||bytes.HasPrefix(trimmed,[]byte("proxies: #"))){return errComplexCatalog}
   header=true;continue
  }
  spaces:=len(line)-len(bytes.TrimLeft(line," "))
  if spaces>=len(line)||line[spaces]=='\t'{return errComplexCatalog}
  item:=bytes.Equal(trimmed,[]byte("-"))||bytes.HasPrefix(trimmed,[]byte("- "))
  if indent<0{
   if !item{return errComplexCatalog}
   indent=spaces;start=current;continue
  }
  if spaces==indent&&item{
   if e:=flush(current);e!=nil{return e}
   start=current;continue
  }
  if spaces<=indent{return errComplexCatalog}
 }
 if !header||start<0{return errComplexCatalog}
 return flush(len(data))
}

// Count serialized bytes without one seek syscall for every proxy.
type catalogSpoolWriter struct{w io.Writer;size,limit int64}
func(w *catalogSpoolWriter) Write(p []byte)(int,error){
 if int64(len(p))>w.limit-w.size{return 0,errCatalogSpoolLimit}
 n,err:=w.w.Write(p);w.size+=int64(n);return n,err
}
