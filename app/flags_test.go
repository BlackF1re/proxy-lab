package app

import (
 "encoding/xml"
 "io"
 "strings"
 "testing"
)

func TestBundledFlags(t *testing.T) {
 b,e:=configFS.ReadFile("static/flags.svg")
 if e!=nil{t.Fatal(e)}
 d:=xml.NewDecoder(strings.NewReader(string(b)))
 depth:=0
 countries:=map[string]bool{}
 for {
  tok,e:=d.Token()
  if e==io.EOF{break}
  if e!=nil{t.Fatalf("invalid flag sprite at byte %d: %v",d.InputOffset(),e)}
  switch s:=tok.(type){
  case xml.StartElement:
   if depth==0 && s.Name.Local!="svg"{t.Fatalf("unexpected root: %s",s.Name.Local)}
   if depth==1 && s.Name.Local=="symbol"{
    id:=""
    for _,a:=range s.Attr{if a.Name.Local=="id"{id=a.Value}}
    if len(id)!=5||!strings.HasPrefix(id,"fi-")||countries[id]{t.Fatalf("invalid or duplicate country symbol: %q",id)}
    countries[id]=true
   }
   depth++
  case xml.EndElement:
   depth--
  }
 }
 if depth!=0||len(countries)!=263{t.Fatalf("depth: %d, country symbols: %d",depth,len(countries))}
 for _,id:=range []string{"fi-de","fi-ea","fi-ec","fi-ru","fi-us","fi-zw"}{if !countries[id]{t.Fatalf("missing flag %s",id)}}
}
