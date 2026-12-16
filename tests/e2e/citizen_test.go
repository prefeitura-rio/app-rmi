package e2e_test

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/prefeitura-rio/app-rmi/internal/models"
)

const (
	// selfDeclaredOrigin is the "origem" the API stamps on a value the citizen declared.
	selfDeclaredOrigin = "self-declared"
	// syncSettleTime is the pause before a value is declared again to restore the
	// citizen. The API answers a write from Redis and a pool of sync workers persists it
	// afterwards, in no fixed order: a second write to the same value sent within
	// milliseconds can be overtaken by the first and lost.
	syncSettleTime = 2 * time.Second
)

// TestCitizenDataWorkflow tests the citizen data workflow: read, declare an address
// and an e-mail, read them back.
//
// It writes to TEST_CPF, so that must be a demonstration citizen. The API has no way
// to remove a self-declared value, so the test declares again the address and the
// e-mail the citizen had declared before it; when there were none (or they came from
// the base data), the ones the test wrote last stay.
func TestCitizenDataWorkflow(t *testing.T) {
	api, cpf := authedClient(t)
	citizenPath := "/citizen/" + cpf

	var before models.CitizenResponse
	if !t.Run("GetCitizenData", func(t *testing.T) {
		resp := api.call(t, http.MethodGet, citizenPath, nil)
		if resp.status == http.StatusNotFound {
			t.Fatalf("GET /citizen/{cpf}: TEST_CPF is not a citizen of this environment (use a demonstration CPF that exists in the citizens collection)")
		}
		expectStatus(t, "GET /citizen/{cpf}", resp, http.StatusOK)
		resp.decode(t, &before)
		if before.CPF != cpf {
			t.Errorf("GET /citizen/{cpf}: the 'cpf' of the response is not the one requested")
		}
	}) {
		t.FailNow()
	}

	// Registered before the first write, so the citizen is restored even when a
	// subtest below fails half way. Cleanups run last to first: the pause comes first.
	t.Cleanup(func() { restoreAddress(t, api, cpf, before.Endereco) })
	t.Cleanup(func() { restoreEmail(t, api, cpf, before.Email) })
	t.Cleanup(func() { time.Sleep(syncSettleTime) })

	t.Run("UpdateSelfDeclaredAddress", func(t *testing.T) {
		// A number that changes on every run: the same address twice in a row, within
		// the re-declaration window, is the 409 asserted below.
		address := e2eAddress(fmt.Sprintf("%d", time.Now().Unix()))

		resp := api.call(t, http.MethodPut, citizenPath+"/address", address)
		expectStatus(t, "PUT /citizen/{cpf}/address", resp, http.StatusOK)

		var got models.CitizenResponse
		current := api.call(t, http.MethodGet, citizenPath, nil)
		expectStatus(t, "GET /citizen/{cpf} after the address", current, http.StatusOK)
		current.decode(t, &got)
		if got.Endereco == nil || got.Endereco.Principal == nil {
			t.Fatalf("GET /citizen/{cpf} has no address after PUT /address")
		}
		assertAddressPrincipal(t, got.Endereco.Principal, address)

		repeat := api.call(t, http.MethodPut, citizenPath+"/address", address)
		expectStatus(t, "PUT /citizen/{cpf}/address with the same address", repeat, http.StatusConflict)
	})

	t.Run("UpdateSelfDeclaredEmail", func(t *testing.T) {
		// A timestamp keeps the e-mail different on every run (same reason as the address).
		email := models.SelfDeclaredEmailInput{Valor: fmt.Sprintf("e2e-%d@example.com", time.Now().Unix())}

		resp := api.call(t, http.MethodPut, citizenPath+"/email", email)
		expectStatus(t, "PUT /citizen/{cpf}/email", resp, http.StatusOK)

		var got models.CitizenResponse
		current := api.call(t, http.MethodGet, citizenPath, nil)
		expectStatus(t, "GET /citizen/{cpf} after the e-mail", current, http.StatusOK)
		current.decode(t, &got)
		if got.Email == nil || got.Email.Principal == nil || got.Email.Principal.Valor == nil {
			t.Fatalf("GET /citizen/{cpf} has no e-mail after PUT /email")
		}
		if *got.Email.Principal.Valor != email.Valor {
			t.Errorf("The e-mail read back is not the one declared")
		}

		repeat := api.call(t, http.MethodPut, citizenPath+"/email", email)
		expectStatus(t, "PUT /citizen/{cpf}/email with the same e-mail", repeat, http.StatusConflict)
	})
}

// e2eAddress is the address the suite declares. The number tells one run from another.
func e2eAddress(number string) models.SelfDeclaredAddressInput {
	complemento := "Teste automatizado"
	tipo := "Rua"
	return models.SelfDeclaredAddressInput{
		Logradouro:     "Rua do Teste E2E",
		Numero:         number,
		Complemento:    &complemento,
		Bairro:         "Centro",
		Municipio:      "Rio de Janeiro",
		Estado:         "RJ",
		CEP:            "20000000",
		TipoLogradouro: &tipo,
	}
}

// assertAddressPrincipal compares the address read back with the one declared.
func assertAddressPrincipal(t *testing.T, got *models.EnderecoPrincipal, want models.SelfDeclaredAddressInput) {
	t.Helper()
	check := func(field string, got *string, want string) {
		t.Helper()
		if got == nil || *got != want {
			t.Errorf("The address %s read back is not the one declared", field)
		}
	}
	check("logradouro", got.Logradouro, want.Logradouro)
	check("numero", got.Numero, want.Numero)
	check("bairro", got.Bairro, want.Bairro)
	check("municipio", got.Municipio, want.Municipio)
	check("estado", got.Estado, want.Estado)
	check("cep", got.CEP, want.CEP)
	if want.Complemento != nil {
		check("complemento", got.Complemento, *want.Complemento)
	}
	if want.TipoLogradouro != nil {
		check("tipo_logradouro", got.TipoLogradouro, *want.TipoLogradouro)
	}
	check("origem", got.Origem, selfDeclaredOrigin)
}

// restoreAddress declares again the address the citizen had declared before the test.
func restoreAddress(t *testing.T, api *apiClient, cpf string, before *models.Endereco) {
	t.Helper()
	if before == nil || before.Principal == nil || before.Principal.Origem == nil || *before.Principal.Origem != selfDeclaredOrigin {
		t.Logf("The citizen had no self-declared address before the test: the one the test wrote stays (the API cannot remove it)")
		return
	}
	p := before.Principal
	if p.Logradouro == nil || p.Numero == nil || p.Bairro == nil || p.Municipio == nil || p.Estado == nil || p.CEP == nil {
		t.Logf("The self-declared address the citizen had is incomplete and cannot be declared again: the one the test wrote stays")
		return
	}
	resp := api.call(t, http.MethodPut, "/citizen/"+cpf+"/address", models.SelfDeclaredAddressInput{
		Logradouro:     *p.Logradouro,
		Numero:         *p.Numero,
		Complemento:    p.Complemento,
		Bairro:         *p.Bairro,
		Municipio:      *p.Municipio,
		Estado:         *p.Estado,
		CEP:            *p.CEP,
		TipoLogradouro: p.TipoLogradouro,
	})
	// 409: the address was not changed (the test failed before writing), nothing to restore.
	if resp.status != http.StatusOK && resp.status != http.StatusConflict {
		t.Errorf("Restoring the address: expected status 200 or 409, got %d. Body: %s", resp.status, resp.summary())
	}
}

// restoreEmail declares again the e-mail the citizen had declared before the test.
func restoreEmail(t *testing.T, api *apiClient, cpf string, before *models.Email) {
	t.Helper()
	if before == nil || before.Principal == nil || before.Principal.Valor == nil ||
		before.Principal.Origem == nil || *before.Principal.Origem != selfDeclaredOrigin {
		t.Logf("The citizen had no self-declared e-mail before the test: the one the test wrote stays (the API cannot remove it)")
		return
	}
	resp := api.call(t, http.MethodPut, "/citizen/"+cpf+"/email", models.SelfDeclaredEmailInput{Valor: *before.Principal.Valor})
	if resp.status != http.StatusOK && resp.status != http.StatusConflict {
		t.Errorf("Restoring the e-mail: expected status 200 or 409, got %d. Body: %s", resp.status, resp.summary())
	}
}
