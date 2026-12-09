package imports

import (
	"context"
	"strconv"
	"testing"
)

// Contract 0111 §5: an import row that breaks a field's check is refused with the field's message on its column.
func TestImportFieldChecks(t *testing.T) {
	s, a := newService(t)
	ctx := context.Background()
	csv := "Nama,Kode,Email,Jam,Umur\n" +
		"Sari,ABC12,sari@contoh.id,08.30,20\n" +
		"Budi,abc12,budi@contoh.id,09:00,30\n" +
		"Ani,XYZ99,bukan-email,18:00,15\n"
	p, err := s.Preview(ctx, a, "kontak", "kontak.csv", []byte(csv), "")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, e := range p.Errors {
		got[e.Column+"@"+strconv.Itoa(e.Row)] = e.Message
	}
	want := map[string]string{
		"Kode@3":  "Kode tiga huruf besar lalu dua angka",
		"Email@4": "Email: alamat email tidak valid",
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s: %q, want %q (all %v)", k, got[k], v, got)
		}
	}
	if len(p.Errors) < 2 {
		t.Fatalf("errors: %+v", p.Errors)
	}
	// a row with only bound failures names each column
	csv = "Nama,Kode,Email,Jam,Umur\nAni,XYZ99,ani@contoh.id,18:00,15\n"
	p, err = s.Preview(ctx, a, "kontak", "kontak2.csv", []byte(csv), "")
	if err != nil {
		t.Fatal(err)
	}
	got = map[string]string{}
	for _, e := range p.Errors {
		got[e.Column] = e.Message
	}
	if got["Jam"] != "Jam maksimal 17:00" || got["Umur"] != "Umur minimal 17" {
		t.Errorf("bounds: %v", got)
	}
}
