package db

import (
	"context"
	"strings"
	"testing"
)

func TestUserPlanCreateDB(t *testing.T) {
	ctx := context.Background()
	my := &mysqlDialect{}
	p, err := my.UserPlan(ctx, nil, "", UserChange{Name: "shop", Host: "%", Password: "x", CreateDB: "shop_db",
		Grant: map[string][]string{"db:shop_%": {"SELECT", "INSERT"}}})
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(p.All(), ";\n")
	for _, want := range []string{
		"CREATE USER 'shop'@'%' IDENTIFIED BY 'x'",
		"CREATE DATABASE `shop_db` CHARACTER SET utf8mb4",
		"GRANT ALL PRIVILEGES ON `shop\\_db`.* TO 'shop'@'%'",
		"GRANT SELECT, INSERT ON `shop\\_%`.* TO 'shop'@'%'",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("mysql plan lacks %q:\n%s", want, got)
		}
	}
	// an already escaped pattern is not escaped twice
	p, err = my.UserPlan(ctx, nil, "", UserChange{Key: "'shop'@'%'", Name: "shop", Host: "%", Grant: map[string][]string{`db:shop\_%`: {"SELECT"}}})
	if err != nil || !strings.Contains(p.Body[0], "`shop\\_%`.*") {
		t.Errorf("escaped pattern: %v %v", p.Body, err)
	}
	if _, err := my.UserPlan(ctx, nil, "", UserChange{Name: "shop", CreateDB: "a%"}); err == nil {
		t.Error("a database name with % was accepted")
	}

	pg := &pgDialect{}
	p, err = pg.UserPlan(ctx, nil, "", UserChange{Name: "shop", Password: "x", CreateDB: "shop"})
	if err != nil {
		t.Fatal(err)
	}
	if p.Tx || p.Body[len(p.Body)-1] != `CREATE DATABASE "shop" OWNER "shop"` {
		t.Errorf("pg plan: %+v", p)
	}

	ms := &mssqlDialect{}
	p, err = ms.UserPlan(ctx, nil, "", UserChange{Name: "shop", Password: "x", CreateDB: "shop"})
	if err != nil {
		t.Fatal(err)
	}
	got = strings.Join(p.Body, "\n")
	if !strings.Contains(got, "CREATE DATABASE [shop]") || !strings.Contains(got, "db_owner") {
		t.Errorf("mssql plan: %s", got)
	}
}
