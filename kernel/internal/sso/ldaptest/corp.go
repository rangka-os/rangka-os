package ldaptest

// The test directory's tree; the service account's password is ServicePassword.
const (
	ServicePassword = "svc-secret"
	Base            = "dc=corp,dc=example"
	People          = "ou=people," + Base
	Groups          = "ou=groups," + Base
	Service         = "cn=svc,ou=system," + Base
)

// GUID is the objectGUID of the Active Directory account cn=Ani Rahma.
var GUID = []byte{0x01, 0xff, 0x00, 0x10, 0x9a, 0xbc, 0xde, 0xf0, 0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88}

// Corp is a test directory: a service account, people with memberOf, groups with member / uniqueMember /
// memberUid, a nested group, a cycle, two entries with one uid, and an Active Directory account that is disabled.
func Corp() []*Entry {
	return []*Entry{
		{DN: Base, Attrs: map[string][]string{"objectClass": {"domain"}}},
		{DN: "ou=system," + Base}, {DN: People}, {DN: Groups},
		{DN: Service, Password: "svc-secret", Attrs: map[string][]string{"cn": {"svc"}}},
		{DN: "uid=sari," + People, Password: "sari-pw", Attrs: map[string][]string{"objectClass": {"person"}, "uid": {"sari"},
			"mail": {"Sari@Corp.Example"}, "displayName": {"Sari Dewi"}, "cn": {"Sari"}, "memberOf": {"cn=kasir," + Groups}}},
		{DN: "uid=budi," + People, Password: "budi-pw", Attrs: map[string][]string{"objectClass": {"person"}, "uid": {"budi"},
			"mail": {"budi@corp.example"}, "cn": {"Budi"}}},
		{DN: "uid=kembar1," + People, Password: "x-pw", Attrs: map[string][]string{"objectClass": {"person"}, "uid": {"kembar"}}},
		{DN: "uid=kembar2," + People, Password: "x-pw", Attrs: map[string][]string{"objectClass": {"person"}, "uid": {"kembar"}}},
		{DN: "cn=Ani Rahma," + People, Password: "ani-pw", Attrs: map[string][]string{"objectClass": {"person"}, "sAMAccountName": {"ani"},
			"mail": {"ani@corp.example"}, "userAccountControl": {"514"}}, Raw: map[string][]byte{"objectGUID": GUID}},
		{DN: "cn=kasir," + Groups, Attrs: map[string][]string{"cn": {"kasir"}, "member": {"uid=sari," + People}}},
		{DN: "cn=staf," + Groups, Attrs: map[string][]string{"cn": {"staf"}, "member": {"cn=kasir," + Groups}}},
		{DN: "cn=manajer," + Groups, Attrs: map[string][]string{"cn": {"manajer"}, "uniqueMember": {"uid=budi," + People}}},
		{DN: "cn=gudang," + Groups, Attrs: map[string][]string{"cn": {"gudang"}, "memberUid": {"budi"}}},
		{DN: "cn=lingkar-a," + Groups, Attrs: map[string][]string{"cn": {"lingkar-a"}, "member": {"cn=staf," + Groups, "cn=lingkar-b," + Groups}}},
		{DN: "cn=lingkar-b," + Groups, Attrs: map[string][]string{"cn": {"lingkar-b"}, "member": {"cn=lingkar-a," + Groups}}},
	}
}
