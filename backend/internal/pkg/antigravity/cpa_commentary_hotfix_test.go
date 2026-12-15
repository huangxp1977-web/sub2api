package antigravity

import (
 "encoding/json"
 "testing"
 "github.com/stretchr/testify/require"
)

func TestCPACommentaryMarkerHotfix(t *testing.T) {
 for _, dummy := range []bool{true,false} {
  t.Run(map[bool]string{true:"gemini",false:"claude"}[dummy],func(t *testing.T){
   content:=json.RawMessage(`[{"type":"thinking","thinking":"Public progress update","signature":"cpa:commentary:v1"},{"type":"tool_use","id":"probe1","name":"connection_probe","input":{"marker":"ok"},"signature":"cpa:commentary:v1"},{"type":"text","text":"cpa:commentary:v1 is mentioned literally"}]`)
   before:=string(content);names:=map[string]string{}
   parts,_,err:=buildParts(content,names,dummy,false)
   require.NoError(t,err);require.Len(t,parts,3)
   require.Equal(t,"Public progress update",parts[0].Text);require.False(t,parts[0].Thought);require.Empty(t,parts[0].ThoughtSignature)
   require.NotNil(t,parts[1].FunctionCall);require.Equal(t,"probe1",parts[1].FunctionCall.ID);require.Equal(t,"connection_probe",parts[1].FunctionCall.Name)
   require.Equal(t,map[string]interface{}{"marker":"ok"},parts[1].FunctionCall.Args)
   if dummy {require.Equal(t,DummyThoughtSignature,parts[1].ThoughtSignature)} else {require.Empty(t,parts[1].ThoughtSignature)}
   require.Equal(t,"cpa:commentary:v1 is mentioned literally",parts[2].Text);require.Equal(t,before,string(content));require.Equal(t,"connection_probe",names["probe1"])
   for _,p:=range parts {require.NotEqual(t,"cpa:commentary:v1",p.ThoughtSignature)}
  })
 }
}
func TestCPACommentaryMarkerHotfixPreservesOtherSignatures(t *testing.T){
 content:=json.RawMessage(`[{"type":"thinking","thinking":"native reasoning","signature":"dmFsaWQ="},{"type":"tool_use","id":"native1","name":"probe","input":{},"signature":"dmFsaWQ="}]`)
 for _,dummy:=range []bool{true,false}{
  parts,_,err:=buildParts(content,map[string]string{},dummy,false);require.NoError(t,err);require.Len(t,parts,2)
  require.True(t,parts[0].Thought);require.Equal(t,"dmFsaWQ=",parts[0].ThoughtSignature);require.Equal(t,"dmFsaWQ=",parts[1].ThoughtSignature)
 }
}
func TestCPACommentaryMarkerHotfixEmptyCommentary(t *testing.T){
 parts,_,err:=buildParts(json.RawMessage(`[{"type":"thinking","thinking":"","signature":"cpa:commentary:v1"},{"type":"text","text":"keep"}]`),map[string]string{},true,false)
 require.NoError(t,err);require.Len(t,parts,1);require.Equal(t,"keep",parts[0].Text)
}
