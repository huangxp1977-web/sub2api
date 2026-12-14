package service

import("testing";"time")
func TestAdmissionTrustSingleAndMulti(t *testing.T){
 now:=ledgerTestNow();sub:=ledgerTestSub();sub.Cards=sub.Cards[:1];sub.WeekCounter=140.0121717;sub.WeekLimit=ledgerFloat(140)
 out:=projectAuthorizedLedger([]authorizedLedgerSubscription{sub},nil,now);q:=out.Accounts[0].SubscriptionWeeklyQuota
 if q==nil {t.Fatal("single card missing explicit admission source")};ledgerTestNear(t,*q.UsageUSD,140.0121717)
 if q.Source!="subscription_ledger"||q.Scope!="subscription_shared"||*q.AccountCount!=1||q.SubscriptionID!=sub.ID||q.GroupID!=sub.GroupID{t.Fatalf("wrong provenance %+v",q)}
 ledgerTestNear(t,*out.Accounts[0].SevenDay.UsageUSD,6)
 for _,status:=range []string{"active","error","paused"}{sub.Cards[0].Status=status;if projectAuthorizedLedger([]authorizedLedgerSubscription{sub},nil,now).Accounts[0].SubscriptionWeeklyQuota==nil{t.Fatal("status lost admission")}}
 for _,anchor:=range []*time.Time{nil,ledgerTimePtr(now),ledgerTimePtr(now.Add(-7*24*time.Hour))}{sub.WeekStart=anchor;q=projectAuthorizedLedger([]authorizedLedgerSubscription{sub},nil,now).Accounts[0].SubscriptionWeeklyQuota;if q==nil||*q.UsageUSD!=sub.WeekCounter{t.Fatal("raw counter erased")};if anchor==nil&&q.WindowStart!=nil{t.Fatal("invented anchor")}}
 multi:=ledgerTestSub();out=projectAuthorizedLedger([]authorizedLedgerSubscription{multi},ledgerInt(3),now);if out.Accounts[0].SubscriptionWeeklyQuota!=nil{t.Fatal("target filter copied shared counter")}
}
func ledgerTimePtr(v time.Time)*time.Time{return &v}
