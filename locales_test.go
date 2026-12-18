package main

import "testing"

func TestNativeLocaleValidatesFieldsAndPaths(t *testing.T) {
	for _, text := range []string{
		`null`, `{"Code":"../en","Name":"English","Strings":{"导入配置":"Import"}}`,
		`{"Code":"ja","Name":"","Strings":{"导入配置":"Import"}}`,
		`{"Code":"ja","Name":"日本語","Strings":{}}`,
		`{"Code":"ja","Name":"日本語","Strings":{"":"Import"}}`,
		`{"Code":"ja","Name":"日本語","Strings":{"导入配置":""}}`,
		`{"Code":"ja","Name":"日本語","Strings":{"导入配置":"Import"},"Script":"ignored"}`,
	} {
		if _, err := parseNativeLocale([]byte(text)); err == nil {
			t.Errorf("accepted invalid locale: %s", text)
		}
	}
	locale, err := parseNativeLocale([]byte(`{"Code":"JA","Name":"日本語","Strings":{"导入配置":"設定を読み込む"}}`))
	if err != nil || locale.Code != "ja" {
		t.Fatalf("locale=%#v err=%v", locale, err)
	}
}

func TestNativeTranslationFallsBackForUnknownText(t *testing.T) {
	previous := nativeLocaleState.Load()
	defer nativeLocaleState.Store(previous)
	if err := loadNativeLocale("en"); err != nil {
		t.Fatal(err)
	}
	if tr("导入配置") != "Import profile" || tr("名称由用户决定") != "名称由用户决定" {
		t.Fatal("translation or fallback failed")
	}
	if err := loadNativeLocale("zh-CN"); err != nil {
		t.Fatal(err)
	}
	if tr("导入配置") != "导入配置" {
		t.Fatal("Chinese locale did not restore source labels")
	}
}
