package server

import "testing"

func TestWithPreferred(t *testing.T) {
	list := []ModelServer{{Name: "8080", Models: []ModelInfo{{ID: "qwen4-35b-a3b"}, {ID: "other"}}}}
	out := withPreferred(list, []string{"QWEN4-35b-a3b"})
	if !out[0].Models[0].Preferred || out[0].Models[1].Preferred {
		t.Fatalf("marks: %+v", out[0].Models)
	}
	if list[0].Models[0].Preferred {
		t.Fatal("the cached list was changed")
	}
	if got := withPreferred(list, nil); got[0].Models[0].Preferred {
		t.Fatal("no auto_prefer: nothing marked")
	}
}
