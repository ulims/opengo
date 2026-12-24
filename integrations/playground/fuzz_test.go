package playground

import "testing"

func FuzzIntegration(f *testing.F) {
	type member struct {
		Name string `json:"name" binding:"required"`
		Age  int    `json:"age" binding:"gte=0,lte=120"`
	}
	f.Add("opal", 20)
	f.Add("", 121)
	validator := New("binding")
	f.Fuzz(func(t *testing.T, name string, age int) {
		if len(name) > 2048 {
			return
		}
		wantValid := name != "" && age >= 0 && age <= 120
		err := validator.Validate([]*member{{Name: name, Age: age}})
		if (err == nil) != wantValid {
			t.Fatalf("validation: age %d, name length %d, want valid %t, err %v", age, len(name), wantValid, err)
		}
	})
}
