package fixture

type Embedded struct{ Name string }
type Value struct{ Embedded }

func Read(v Value) string { return v.Embedded.Name }
