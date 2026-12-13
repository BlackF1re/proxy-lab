package app

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLabRuntimeStates(t *testing.T){
	p:=filepath.Join(t.TempDir(),"control.json")
	t.Setenv("SUB_CHECK_CONTROL_FILE",p)
	t.Setenv("SUB_CHECK_QUALITY_FILE","")
	if e:=os.WriteFile(p,[]byte(`{"continuous":false}`),0600);e!=nil{t.Fatal(e)}
	a:=&App{}
	if state,_,_:=a.labState();state!="armed"{t.Fatal(state)}
	if e:=os.WriteFile(p,[]byte(`{"continuous":true}`),0600);e!=nil{t.Fatal(e)}
	if state,_,next:=a.labState();state!="awaiting"||next<=0{t.Fatalf("%s %d",state,next)}
	a.checking.Store(true)
	if state,_,_:=a.labState();state!="processing"{t.Fatal(state)}
	a.stopLabCheck()
	if state,detail,_:=a.labState();state!="processing"||detail!="stopping"{t.Fatalf("%s %s",state,detail)}
	a.checking.Store(false)
	if state,detail,_:=a.labState();state!="armed"||detail!="paused"{t.Fatalf("%s %s",state,detail)}
	message:="test fatal error"
	a.labError.Store(&message)
	if state,detail,_:=a.labState();state!="alert"||detail!=message{t.Fatalf("%s %s",state,detail)}
}
