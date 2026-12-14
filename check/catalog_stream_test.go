package check

import (
 "bytes"
 "crypto/sha256"
 "encoding/hex"
 "testing"
)

func TestStreamingQualityBody(t *testing.T){
 raw:=append(bytes.Repeat([]byte("a"),16382),[]byte("cross-boundary-marker")...)
 sum:=sha256.Sum256(raw)
 q:=qualityTarget{MinBytes:100,Marker:"cross-boundary-marker",SHA256:hex.EncodeToString(sum[:])}
 if err:=validateQualityBody(bytes.NewReader(raw),q,int64(len(raw)));err!=nil{t.Fatal(err)}
 if err:=validateQualityBody(bytes.NewReader(raw[:len(raw)-1]),q,int64(len(raw)));err==nil{t.Fatal("accepted truncated response")}
 q.Marker="absent"
 if err:=validateQualityBody(bytes.NewReader(raw),q,-1);err==nil{t.Fatal("accepted missing marker")}
 q.Marker=""
 q.SHA256=hex.EncodeToString(make([]byte,32))
 if err:=validateQualityBody(bytes.NewReader(raw),q,-1);err==nil{t.Fatal("accepted wrong digest")}
 q.SHA256=""
 if err:=validateQualityBody(bytes.NewReader(make([]byte,(2<<20)+1)),q,-1);err==nil{t.Fatal("accepted oversized body")}
}
