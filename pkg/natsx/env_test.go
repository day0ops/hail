package natsx

import "testing"

// TestReplicasFromEnv checks the default, a valid count and the rejected
// values of NATS_REPLICAS.
func TestReplicasFromEnv(t *testing.T) {
	cases := []struct {
		env     string
		want    int
		wantErr bool
	}{
		{env: "", want: 1},
		{env: "3", want: 3},
		{env: "0", wantErr: true},
		{env: "-1", wantErr: true},
		{env: "three", wantErr: true},
	}
	for _, c := range cases {
		t.Run(c.env, func(t *testing.T) {
			t.Setenv(replicasEnv, c.env)
			got, err := ReplicasFromEnv()
			if (err != nil) != c.wantErr {
				t.Fatalf("ReplicasFromEnv() error = %v, wantErr %v", err, c.wantErr)
			}
			if got != c.want {
				t.Errorf("ReplicasFromEnv() = %d, want %d", got, c.want)
			}
		})
	}
}
