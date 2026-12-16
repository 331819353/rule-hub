package platform

import (
	"net/http/httptest"
	"testing"
)

func TestReleaseActorRequiresExactPublicationEvidence(t *testing.T) {
	obj := &object{OwnerID: "new-owner", Publications: map[string]publication{"first:one": {Version: 1}, "second:two": {Version: 2}, "second:retry": {Version: 2}}}
	if got := releaseActor(obj, &version{Version: 1, By: "recorded"}); got != "recorded" {
		t.Fatalf("overrode recorded publisher: %s", got)
	}
	if got := releaseActor(obj, &version{Version: 2}); got != "second" {
		t.Fatalf("failed to recover exact publisher: %s", got)
	}
	if got := releaseActor(obj, &version{Version: 3}); got != "" {
		t.Fatalf("invented owner fallback: %s", got)
	}
	obj.Publications["other:retry"] = publication{Version: 2}
	if got := releaseActor(obj, &version{Version: 2}); got != "" {
		t.Fatalf("accepted ambiguous publisher: %s", got)
	}
}

// TestHistoricalPublisherDirectoryUsesOnlyIdentifiedActors 在单个事务的临时表中核对发布人，退出即回滚。
func TestHistoricalPublisherDirectoryUsesOnlyIdentifiedActors(t *testing.T) {
	db := testSharedPostgres(t, "")
	ctx := t.Context()
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	_, err = tx.Exec(ctx, `CREATE TEMP TABLE rulehub_local_identities (user_id text, issuer text, subject text, display_name text) ON COMMIT DROP;
		INSERT INTO rulehub_local_identities VALUES ('user_support_a','haier-iam','new-account','新身份'),
		('stable','haier-iam','employee','新姓名'), ('noname','haier-iam','employee-two',''),('local','rulehub-local','secondary','')`)
	if err != nil {
		t.Fatal(err)
	}
	published := versionView(&object{}, &version{Version: 1, By: "stable", ByAccount: "employee", ByName: "发版时姓名"})
	items := []body{published, {"publishedBy": "stable"}, {"publishedBy": "noname"}, {"publishedBy": localAdminUserID}, {"publishedBy": "local"}, {"publishedBy": "removed"}, {}}
	if err := resolveHistoricalPublishers(&request{tx: tx, r: httptest.NewRequest("GET", "/", nil)}, items); err != nil {
		t.Fatal(err)
	}
	if items[0]["publishedByName"] != "发版时姓名" || items[1]["publishedByName"] != "新姓名" || items[1]["publishedByAccount"] != "employee" || items[2]["publishedByAccount"] != "employee-two" ||
		items[3]["publishedByAccount"] != nil || items[3]["publisherCurrentBinding"].(body)["account"] != "new-account" || items[4]["publishedByAccount"] != "secondary" ||
		items[5]["publishedByName"] != nil || items[5]["publishedBy"] != "removed" || len(items[6]) != 0 {
		t.Fatalf("incorrect historical publisher resolution: %+v", items)
	}
}
