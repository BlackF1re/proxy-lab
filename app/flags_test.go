package app

import (
 "encoding/xml"
 "io"
 "strings"
 "testing"
)
func TestBundledFlags(t *testing.T){
 b,e:=configFS.ReadFile("static/flags.svg");if e!=nil{t.Fatal(e)}
 d:=xml.NewDecoder(strings.NewReader(string(b)));count:=0;de:=false
 for {tok,e:=d.Token();if e==io.EOF{break};if e!=nil{t.Fatal(e)};if s,ok:=tok.(xml.StartElement);ok&&s.Name.Local=="symbol"{count++;for _,a:=range s.Attr{if a.Name.Local=="id"&&a.Value=="fi-de"{de=true}}}}
 if count<249||!de{t.Fatalf("flags: %d, Germany: %t",count,de)}
}
