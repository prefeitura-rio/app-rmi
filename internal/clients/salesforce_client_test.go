package clients

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSalesforceClient_Configured(t *testing.T) {
	assert.False(t, (*SalesforceClient)(nil).Configured())
	assert.False(t, NewSalesforceClient("", time.Second, StaticBearerToken("t")).Configured())
	assert.False(t, NewSalesforceClient("https://x", time.Second, nil).Configured())
	assert.True(t, NewSalesforceClient("https://x/", time.Second, StaticBearerToken("t")).Configured())
}

func TestSalesforceClient_CreateOrUpdateCidadao_Success(t *testing.T) {
	var gotAuth string
	var gotBody map[string]interface{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "/api/private/cidadao", r.URL.Path)
		assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
		gotAuth = r.Header.Get("Authorization")
		raw, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(raw, &gotBody))
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"status":"created","accountId":"001be00000ZPNrIAAX"}`))
	}))
	defer srv.Close()
	client := NewSalesforceClient(srv.URL, time.Second, StaticBearerToken("test-jwt"))
	resp, err := client.CreateOrUpdateCidadao(context.Background(), &SalesforceCidadaoCreateRequest{
		CPF:         "14202478754",
		Nome:        "Maria Silva",
		Email:       "maria@test.com",
		Telefone1:   "5521988888888",
		Genero:      "Mulher_cisgenero",
		Raca:        "Parda",
		Idioma:      []string{"Portugues_Brasil"},
		ContaOrigem: "Portal Pref.Rio",
	})
	require.NoError(t, err)
	assert.Equal(t, "Bearer test-jwt", gotAuth)
	assert.Equal(t, "14202478754", gotBody["cpf"])
	assert.Equal(t, "created", resp.Status)
	assert.Equal(t, "001be00000ZPNrIAAX", resp.AccountID)
}

func TestSalesforceClient_CreateOrUpdateCidadao_StringBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`"001be00000ZPNrIAAX"`))
	}))
	defer srv.Close()
	client := NewSalesforceClient(srv.URL, time.Second, StaticBearerToken("jwt"))
	resp, err := client.CreateOrUpdateCidadao(context.Background(), &SalesforceCidadaoCreateRequest{
		CPF:  "14202478754",
		Nome: "Maria",
	})
	require.NoError(t, err)
	assert.Equal(t, "created", resp.Status)
	assert.Equal(t, "001be00000ZPNrIAAX", resp.AccountID)
}

func TestDecodeSalesforceCreateResponse(t *testing.T) {
	out, err := decodeSalesforceCreateResponse([]byte(`{"status":"created","accountId":"001abc"}`))
	require.NoError(t, err)
	assert.Equal(t, "001abc", out.AccountID)

	out, err = decodeSalesforceCreateResponse([]byte(`"created"`))
	require.NoError(t, err)
	assert.Equal(t, "created", out.Status)
	assert.Empty(t, out.AccountID)

	out, err = decodeSalesforceCreateResponse(nil)
	require.NoError(t, err)
	assert.Equal(t, "created", out.Status)
}

func TestSalesforceClient_GetCidadao_Success(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodGet, r.Method)
		assert.Equal(t, "/api/private/cidadao/14202478754", r.URL.Path)
		assert.Equal(t, "Bearer keycloak-jwt", r.Header.Get("Authorization"))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{
			"accountId":"001be00000XqUOzAAN",
			"cpf":"14202478754",
			"nome":"Maria",
			"email":"maria@test.com",
			"telefone1":"5521988888888",
			"genero":"Homem_cisgenero",
			"idioma":["Portugues_Brasil"],
			"isTourist":false,
			"endereco":{"cidade":"Rio de Janeiro","estado":"RJ"}
		}`))
	}))
	defer srv.Close()
	client := NewSalesforceClient(srv.URL+"/", time.Second, StaticBearerToken("keycloak-jwt"))
	got, err := client.GetCidadao(context.Background(), "14202478754")
	require.NoError(t, err)
	assert.Equal(t, "001be00000XqUOzAAN", got.AccountID)
	assert.Equal(t, "maria@test.com", got.Email)
	require.NotNil(t, got.Endereco)
	assert.Equal(t, "Rio de Janeiro", got.Endereco.Cidade)
	assert.Equal(t, []string{"Portugues_Brasil"}, got.Idioma)
}

func TestDecodeSalesforceCidadaoResponse_HomologExportShape(t *testing.T) {
	got, err := decodeSalesforceCidadaoResponse([]byte(`{
		"relacionados":{"ordensServico":[],"ligacoes":[],"protocolos":[]},
		"consentimento":[
			{"canais":[],"descricao":"Informacoes da cidade","codigo":"PREF_Info_Cidade"}
		],
		"dadosPessoais":{
			"email":"andrelopesbr1999@gmail.com",
			"sobrenome":"Nome",
			"primeiroNome":"Meu"
		},
		"dataExportacao":"2026-08-25T12:01:17Z",
		"cpf":"02075979600"
	}`))
	require.NoError(t, err)
	assert.Equal(t, "02075979600", got.CPF)
	assert.Equal(t, "andrelopesbr1999@gmail.com", got.Email)
	assert.Equal(t, "Meu Nome", got.Nome)
	require.Len(t, got.Consentimento, 1)
	assert.Equal(t, "PREF_Info_Cidade", got.Consentimento[0].Categoria)
	assert.Equal(t, "", got.Consentimento[0].Acao)
}

func TestSalesforceClient_WithBearerToken_ForwardsJWT(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer inbound-jwt", r.Header.Get("Authorization"))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"accountId":"001","cpf":"14202478754"}`))
	}))
	defer srv.Close()
	base := NewSalesforceClient(srv.URL, time.Second, StaticBearerToken("service-jwt"))
	got, err := base.WithBearerToken("inbound-jwt").GetCidadao(context.Background(), "14202478754")
	require.NoError(t, err)
	assert.Equal(t, "001", got.AccountID)
}

func TestSalesforceClient_PatchCidadao_Success(t *testing.T) {
	var gotBody map[string]interface{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPatch, r.Method)
		assert.Equal(t, "Bearer jwt", r.Header.Get("Authorization"))
		assert.Equal(t, "/api/private/cidadao/14202478754", r.URL.Path)
		raw, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(raw, &gotBody))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{
			"accountId":"001be00000XqUOzAAN",
			"cpf":"14202478754",
			"email":"a@b.com",
			"canalOrigem":"Portal Pref.Rio",
			"canalUltimaModificacao":"Portal Pref.Rio"
		}`))
	}))
	defer srv.Close()
	client := NewSalesforceClient(srv.URL, time.Second, StaticBearerToken("jwt"))
	patch := NewSalesforcePatch()
	patch.Put("email", "a@b.com")
	patch.Put("primeiroNome", "Joao")
	patch.Put("cidade", "Rio de Janeiro")
	patch.Put("genero", "Homem_cisgenero")
	patch.Put("contaOrigem", "Portal Pref.Rio")
	resp, err := client.PatchCidadao(context.Background(), "14202478754", patch)
	require.NoError(t, err)
	assert.Equal(t, "Joao", gotBody["primeiroNome"])
	assert.Equal(t, "Portal Pref.Rio", gotBody["contaOrigem"])
	assert.Equal(t, "001be00000XqUOzAAN", resp.AccountID)
	assert.Equal(t, "a@b.com", resp.Email)
	assert.Equal(t, "Portal Pref.Rio", resp.CanalUltimaModificacao)
}

func TestSalesforceClient_PatchCidadao_AckReGets(t *testing.T) {
	gets := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPatch:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"cpf":"14202478754","camposAtualizados":["email"],"dataAtualizacao":"2026-08-26T12:00:00Z"}`))
		case http.MethodGet:
			gets++
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"accountId":"001abc","cpf":"14202478754","nome":"Ana","email":"a@b.com"}`))
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer srv.Close()
	client := NewSalesforceClient(srv.URL, time.Second, StaticBearerToken("jwt"))
	patch := NewSalesforcePatch()
	patch.PutIfNonempty("email", "a@b.com")
	patch.Put("contaOrigem", "Portal Pref.Rio")
	resp, err := client.PatchCidadao(context.Background(), "14202478754", patch)
	require.NoError(t, err)
	assert.Equal(t, 1, gets)
	assert.Equal(t, "001abc", resp.AccountID)
	assert.Equal(t, "Ana", resp.Nome)
	assert.Equal(t, "a@b.com", resp.Email)
}

func TestDecodeSalesforceCidadaoResponse_FlatDTO(t *testing.T) {
	got, err := decodeSalesforceCidadaoResponse([]byte(`{
		"accountId":"001be00000d6EBVAA2",
		"cpf":"02075979600",
		"nome":"André Cardoso",
		"email":"andrelopesbr1999@gmail.com",
		"telefone1":"5521988888888",
		"idioma":["Portugues_Brasil"],
		"consentimento":null,
		"canalOrigem":"Portal Pref.Rio",
		"canalUltimaModificacao":"Portal Pref.Rio"
	}`))
	require.NoError(t, err)
	assert.Equal(t, "001be00000d6EBVAA2", got.AccountID)
	assert.Equal(t, "André Cardoso", got.Nome)
	assert.Equal(t, "andrelopesbr1999@gmail.com", got.Email)
	assert.Equal(t, []string{"Portugues_Brasil"}, got.Idioma)
	assert.Nil(t, got.Consentimento)
}

func TestDecodeSalesforceCidadaoResponse_HomologPersonAccount(t *testing.T) {
	got, err := decodeSalesforceCidadaoResponse([]byte(`{
		"accountId":"001be00000d6EBVAA2",
		"cpf":"02075979600",
		"nome":"Meu Nome",
		"nomeExibicao":"RMI-SF-172653",
		"email":"andrelopesbr1999@gmail.com",
		"telefone1":"5521988888888",
		"telefonePrincipal":null,
		"tipoTelefone1":"Celular",
		"genero":"Homem_cisgenero",
		"raca":"Branca",
		"nacionalidade":"Brasil",
		"isTourist":false,
		"idioma":["Portugues_Brasil"],
		"endereco":null,
		"consentimento":[
			{"categoria":"PREF_Lembrete_Pagamento","status":"IN","canal":"Phone","finalidade":"Lembretes de pagamento","data":"2026-08-31T17:33:49Z"},
			{"categoria":"PREF_Lembrete_Pagamento","status":"IN","canal":"Email","finalidade":"Lembretes de pagamento","data":"2026-08-31T17:33:49Z"}
		],
		"canalOrigem":"Portal Pref.Rio",
		"canalUltimaModificacao":"Portal Pref.Rio"
	}`))
	require.NoError(t, err)
	assert.Equal(t, "001be00000d6EBVAA2", got.AccountID)
	assert.Equal(t, "5521988888888", got.Telefone1)
	assert.Equal(t, "Celular", got.TipoTelefone1)
	assert.Equal(t, "Branca", got.Raca)
	assert.False(t, got.IsTourist)
	require.Len(t, got.Consentimento, 2)
	assert.Equal(t, "Phone", got.Consentimento[0].Canal)
	assert.Equal(t, "PREF_Lembrete_Pagamento", got.Consentimento[0].Categoria)
}

func TestNormalizeSalesforcePhone(t *testing.T) {
	assert.Equal(t, "", NormalizeSalesforcePhone(""))
	assert.Equal(t, "5521988888888", NormalizeSalesforcePhone("21988888888"))
	assert.Equal(t, "5521988888888", NormalizeSalesforcePhone("5521988888888"))
	assert.Equal(t, "5521988888888", NormalizeSalesforcePhone("+55 21 98888-8888"))
}

func TestSalesforceClient_APIError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"errors":[{"code":"DADOS_INVALIDOS","message":"O campo Telefone 1 é obrigatório."}]}`))
	}))
	defer srv.Close()
	client := NewSalesforceClient(srv.URL, time.Second, StaticBearerToken("jwt"))
	_, err := client.GetCidadao(context.Background(), "14202478754")
	require.Error(t, err)
	var apiErr *SalesforceAPIError
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, http.StatusBadRequest, apiErr.StatusCode)
	require.Len(t, apiErr.Errors, 1)
	assert.Equal(t, "DADOS_INVALIDOS", apiErr.Errors[0].Code)
	assert.False(t, apiErr.IsNotFound())
	assert.False(t, apiErr.IsUnauthorized())
}

func TestSalesforceClient_NotFound(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"errors":[{"code":"NAO_ENCONTRADO","message":"not found"}]}`))
	}))
	defer srv.Close()
	client := NewSalesforceClient(srv.URL, time.Second, StaticBearerToken("jwt"))
	_, err := client.PatchCidadao(context.Background(), "14202478754", NewSalesforcePatch().Put("email", "a@b.com"))
	require.Error(t, err)
	var apiErr *SalesforceAPIError
	require.ErrorAs(t, err, &apiErr)
	assert.True(t, apiErr.IsNotFound())
}

func TestSalesforceClient_RequiresConfig(t *testing.T) {
	_, err := NewSalesforceClient("", time.Second, StaticBearerToken("jwt")).GetCidadao(context.Background(), "14202478754")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "base URL")

	_, err = NewSalesforceClient("https://sf.example.com", time.Second, nil).GetCidadao(context.Background(), "14202478754")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "token source")

	_, err = NewSalesforceClient("https://sf.example.com", time.Second, StaticBearerToken("jwt")).CreateOrUpdateCidadao(context.Background(), nil)
	require.Error(t, err)
}

func TestSalesforceClient_PatchCidadaoConsentimento_Success(t *testing.T) {
	var gotBody map[string]interface{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPatch, r.Method)
		assert.Equal(t, "/api/private/cidadao/14202478754/consentimento", r.URL.Path)
		assert.Equal(t, "Bearer user-jwt", r.Header.Get("Authorization"))
		raw, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(raw, &gotBody))
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	client := NewSalesforceClient(srv.URL, time.Second, StaticBearerToken("user-jwt"))
	err := client.PatchCidadaoConsentimento(context.Background(), "14202478754", &SalesforceConsentimentoPatchRequest{
		Categoria: "PREF_Lembrete_Pagamento",
		Acao:      "optout",
		Motivo:    "Too_Many_Messages",
		Origem:    "Portal Pref.Rio",
	})
	require.NoError(t, err)
	assert.Equal(t, "optout", gotBody["acao"])
	assert.Equal(t, "Too_Many_Messages", gotBody["motivo"])
}

func TestSalesforceClient_PatchCidadaoConsentimento_RequiresMotivoOnOptout(t *testing.T) {
	client := NewSalesforceClient("https://sf.example.com", time.Second, StaticBearerToken("jwt"))
	err := client.PatchCidadaoConsentimento(context.Background(), "14202478754", &SalesforceConsentimentoPatchRequest{
		Categoria: "PREF_Lembrete_Pagamento",
		Acao:      "optout",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "motivo")
}

func TestSalesforceClient_ExportarCidadao_Success(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodGet, r.Method)
		assert.Equal(t, "/api/private/cidadao/52998224725/exportar", r.URL.Path)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{
			"cpf":"52998224725",
			"dataExportacao":"2026-07-01T19:31:18Z",
			"dadosPessoais":{"primeiroNome":"TESTE","email":"cidadao@exemplo.com"},
			"relacionados":{"protocolos":[],"ligacoes":[],"ordensServico":[]},
			"consentimento":[
				{"codigo":"PREF_Lembrete_Pagamento","descricao":"Lembretes de pagamento","canais":[
					{"canal":"Email","status":"IN","tipo":"optin"}
				]},
				{"codigo":"PREF_Info_Cidade","descricao":"Informações da cidade","canais":[]}
			]
		}`))
	}))
	defer srv.Close()
	client := NewSalesforceClient(srv.URL, time.Second, StaticBearerToken("jwt"))
	got, err := client.ExportarCidadao(context.Background(), "52998224725")
	require.NoError(t, err)
	assert.Equal(t, "52998224725", got.CPF)
	assert.Equal(t, "TESTE", got.DadosPessoais["primeiroNome"])
	require.Len(t, got.Consentimento, 2)
	assert.Equal(t, "PREF_Lembrete_Pagamento", got.Consentimento[0].Codigo)
	require.Len(t, got.Consentimento[0].Canais, 1)
	assert.Equal(t, "Email", got.Consentimento[0].Canais[0].Canal)
	assert.Equal(t, "IN", got.Consentimento[0].Canais[0].Status)
}

func TestSalesforceClient_AnonimizarCidadao_Accepted(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "/api/private/cidadao/52998224725/anonimizar", r.URL.Path)
		assert.Equal(t, int64(0), r.ContentLength)
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{
			"numeroSolicitacao":"PRIVRTBF-00000002",
			"cpf":"52998224725",
			"status":"enfileirado",
			"dataSolicitacao":"2026-07-01T19:38:17Z"
		}`))
	}))
	defer srv.Close()
	client := NewSalesforceClient(srv.URL, time.Second, StaticBearerToken("jwt"))
	got, err := client.AnonimizarCidadao(context.Background(), "52998224725")
	require.NoError(t, err)
	assert.Equal(t, "PRIVRTBF-00000002", got.NumeroSolicitacao)
	assert.Equal(t, "enfileirado", got.Status)
}

func TestSalesforceClient_AnonimizarCidadao_Conflict(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{
			"numeroSolicitacao":"PRIVRTBF-00000002",
			"cpf":"52998224725",
			"status":"enfileirado",
			"dataSolicitacao":"2026-07-01T19:38:17Z"
		}`))
	}))
	defer srv.Close()
	client := NewSalesforceClient(srv.URL, time.Second, StaticBearerToken("jwt"))
	got, err := client.AnonimizarCidadao(context.Background(), "52998224725")
	require.Error(t, err)
	require.NotNil(t, got)
	assert.Equal(t, "PRIVRTBF-00000002", got.NumeroSolicitacao)
	var apiErr *SalesforceAPIError
	require.ErrorAs(t, err, &apiErr)
	assert.True(t, apiErr.IsConflict())
}

func TestSalesforceClient_GetAnonimizacao_Success(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/private/anonimizacao/PRIVRTBF-00000002", r.URL.Path)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{
			"numeroSolicitacao":"PRIVRTBF-00000002",
			"status":"concluido",
			"dataSolicitacao":"2026-07-01T19:38:17Z",
			"dataConclusao":"2026-07-01T19:40:05Z"
		}`))
	}))
	defer srv.Close()
	client := NewSalesforceClient(srv.URL, time.Second, StaticBearerToken("jwt"))
	got, err := client.GetAnonimizacao(context.Background(), "PRIVRTBF-00000002")
	require.NoError(t, err)
	assert.Equal(t, "concluido", got.Status)
}

func TestSalesforceClient_ListChamados_Success(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodGet, r.Method)
		assert.Equal(t, "/api/private/chamados", r.URL.Path)
		assert.Equal(t, "Bearer user-jwt", r.Header.Get("Authorization"))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"protocolos":[{"protocolo":"RIO-2026-00011171","status":"Em andamento","ordens_de_servico":[]}]}`))
	}))
	defer srv.Close()
	client := NewSalesforceClient(srv.URL, time.Second, StaticBearerToken("user-jwt"))
	got, err := client.ListChamados(context.Background())
	require.NoError(t, err)
	require.Len(t, got.Protocolos, 1)
	assert.Equal(t, "RIO-2026-00011171", got.Protocolos[0].Protocolo)
}

func TestSalesforceClient_GetChamado_Success(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/private/chamados/RIO-2026-00011171", r.URL.Path)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"protocolo":"RIO-2026-00011171","status":"Em andamento","ordens_de_servico":[{"codigoOs":"00000109","isClosed":false,"isOverdue":false}]}`))
	}))
	defer srv.Close()
	client := NewSalesforceClient(srv.URL, time.Second, StaticBearerToken("jwt"))
	got, err := client.GetChamado(context.Background(), "RIO-2026-00011171")
	require.NoError(t, err)
	assert.Equal(t, "RIO-2026-00011171", got.Protocolo)
	require.Len(t, got.OrdensDeServico, 1)
	assert.Equal(t, "00000109", got.OrdensDeServico[0].CodigoOs)
}

func TestSalesforceClient_PrivacyAndChamados_ValidationErrors(t *testing.T) {
	client := NewSalesforceClient("https://sf.example.com", time.Second, StaticBearerToken("jwt"))

	err := client.PatchCidadaoConsentimento(context.Background(), "", &SalesforceConsentimentoPatchRequest{Categoria: "x", Acao: "optin"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cpf")

	err = client.PatchCidadaoConsentimento(context.Background(), "14202478754", nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "nil")

	err = client.PatchCidadaoConsentimento(context.Background(), "14202478754", &SalesforceConsentimentoPatchRequest{Acao: "optin"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "categoria")

	err = client.PatchCidadaoConsentimento(context.Background(), "14202478754", &SalesforceConsentimentoPatchRequest{Categoria: "x"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "acao")

	_, err = client.ExportarCidadao(context.Background(), "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cpf")

	_, err = client.AnonimizarCidadao(context.Background(), "  ")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cpf")

	_, err = client.GetAnonimizacao(context.Background(), "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "numeroSolicitacao")

	_, err = client.GetChamado(context.Background(), "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "protocolo")
}

func TestSalesforceClient_PrivacyAndChamados_UpstreamErrors(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
	}{
		{"bad_request", http.StatusBadRequest, `{"errors":[{"code":"DADOS_INVALIDOS","message":"campo inválido"}]}`},
		{"unauthorized", http.StatusUnauthorized, `{"errors":[{"code":"NAO_AUTORIZADO","message":"token inválido"}]}`},
		{"not_found", http.StatusNotFound, `{"errors":[{"code":"NAO_ENCONTRADO","message":"não encontrado"}]}`},
		{"server", http.StatusInternalServerError, `{"errors":[{"code":"ERRO_INTERNO","message":"falha"}]}`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			client := NewSalesforceClient(srv.URL, time.Second, StaticBearerToken("jwt"))

			err := client.PatchCidadaoConsentimento(context.Background(), "14202478754", &SalesforceConsentimentoPatchRequest{
				Categoria: "PREF_Lembrete_Pagamento",
				Acao:      "optin",
				Origem:    "Portal Pref.Rio",
			})
			require.Error(t, err)
			var apiErr *SalesforceAPIError
			require.ErrorAs(t, err, &apiErr)
			assert.Equal(t, tc.status, apiErr.StatusCode)
			require.NotEmpty(t, apiErr.Errors)

			_, err = client.ExportarCidadao(context.Background(), "14202478754")
			require.ErrorAs(t, err, &apiErr)
			assert.Equal(t, tc.status, apiErr.StatusCode)

			_, err = client.GetAnonimizacao(context.Background(), "PRIV-1")
			require.ErrorAs(t, err, &apiErr)
			assert.Equal(t, tc.status, apiErr.StatusCode)

			_, err = client.ListChamados(context.Background())
			require.ErrorAs(t, err, &apiErr)
			assert.Equal(t, tc.status, apiErr.StatusCode)

			_, err = client.GetChamado(context.Background(), "RIO-1")
			require.ErrorAs(t, err, &apiErr)
			assert.Equal(t, tc.status, apiErr.StatusCode)

			if tc.status != http.StatusConflict {
				_, err = client.AnonimizarCidadao(context.Background(), "14202478754")
				require.ErrorAs(t, err, &apiErr)
				assert.Equal(t, tc.status, apiErr.StatusCode)
			}
		})
	}
}

func TestSalesforceClient_AnonimizarCidadao_Upstream400WithoutStatusBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"errors":[{"code":"DADOS_INVALIDOS","message":"cpf inválido"}]}`))
	}))
	defer srv.Close()
	client := NewSalesforceClient(srv.URL, time.Second, StaticBearerToken("jwt"))
	got, err := client.AnonimizarCidadao(context.Background(), "14202478754")
	require.Error(t, err)
	assert.Nil(t, got)
	var apiErr *SalesforceAPIError
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, http.StatusBadRequest, apiErr.StatusCode)
	assert.False(t, apiErr.IsConflict())
}

func TestSalesforceAPIError_IsConflict(t *testing.T) {
	assert.False(t, (*SalesforceAPIError)(nil).IsConflict())
	assert.False(t, (&SalesforceAPIError{StatusCode: 404}).IsConflict())
	assert.True(t, (&SalesforceAPIError{StatusCode: 409}).IsConflict())
}

func TestSalesforceAPIError_IsRetryable(t *testing.T) {
	assert.False(t, (*SalesforceAPIError)(nil).IsRetryable())
	assert.False(t, (&SalesforceAPIError{StatusCode: 400}).IsRetryable())
	assert.False(t, (&SalesforceAPIError{StatusCode: 404}).IsRetryable())
	assert.True(t, (&SalesforceAPIError{StatusCode: 429}).IsRetryable())
	assert.True(t, (&SalesforceAPIError{StatusCode: 500}).IsRetryable())
	assert.True(t, (&SalesforceAPIError{StatusCode: 503}).IsRetryable())
}

func TestSalesforceClient_PatchCidadaoConsentimento_ConflictIsSuccess(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"errors":[{"code":"CONFLICT","message":"já no status"}]}`))
	}))
	defer srv.Close()
	client := NewSalesforceClient(srv.URL, time.Second, StaticBearerToken("jwt"))
	err := client.PatchCidadaoConsentimento(context.Background(), "14202478754", &SalesforceConsentimentoPatchRequest{
		Categoria: "PREF_Lembrete_Pagamento",
		Acao:      "optin",
	})
	require.NoError(t, err)
}

func TestSalesforceClient_RetriesTransientThenSucceeds(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&calls, 1)
		if n < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"errors":[{"code":"UNAVAILABLE","message":"try again"}]}`))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"cpf":"14202478754","accountId":"001"}`))
	}))
	defer srv.Close()
	client := NewSalesforceClient(srv.URL, time.Second, StaticBearerToken("jwt"))
	got, err := client.GetCidadao(context.Background(), "14202478754")
	require.NoError(t, err)
	assert.Equal(t, "001", got.AccountID)
	assert.Equal(t, int32(3), atomic.LoadInt32(&calls))
}

func TestSalesforceClient_DoesNotRetryClientErrors(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"errors":[{"code":"DADOS_INVALIDOS","message":"bad"}]}`))
	}))
	defer srv.Close()
	client := NewSalesforceClient(srv.URL, time.Second, StaticBearerToken("jwt"))
	_, err := client.GetCidadao(context.Background(), "14202478754")
	require.Error(t, err)
	assert.Equal(t, int32(1), atomic.LoadInt32(&calls))
}

// Synthetic citizen data an upstream 5xx may echo in its body; none of it may reach an error string.
const (
	syntheticSalesforceNome       = "Fulana Sintetica de Tal"
	syntheticSalesforceEmail      = "fulana.sintetica@example.invalid"
	syntheticSalesforceTelefone   = "5521900000000"
	syntheticSalesforceNascimento = "1990-01-02"
	syntheticSalesforceLogradouro = "Rua Sintetica 123"
)

func syntheticSalesforceCitizenBody() string {
	return fmt.Sprintf(`{"nome":%q,"email":%q,"telefone1":%q,"dataNascimento":%q,"endereco":{"logradouro":%q}}`,
		syntheticSalesforceNome, syntheticSalesforceEmail, syntheticSalesforceTelefone,
		syntheticSalesforceNascimento, syntheticSalesforceLogradouro)
}

func assertNoSyntheticSalesforceCitizenData(t *testing.T, text string) {
	t.Helper()
	for _, value := range []string{
		syntheticSalesforceNome, syntheticSalesforceEmail, syntheticSalesforceTelefone,
		syntheticSalesforceNascimento, syntheticSalesforceLogradouro, "Sintetica",
	} {
		assert.NotContains(t, text, value)
	}
}

func TestSalesforceAPIError_ServerErrorDoesNotEchoBody(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.Header().Set("X-Correlation-Id", "3f2a9c1e-7b4d-4e8a-9a51-0c6d2e8f1b77")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(syntheticSalesforceCitizenBody()))
	}))
	defer srv.Close()
	client := NewSalesforceClient(srv.URL, time.Second, StaticBearerToken("jwt"))

	operations := map[string]func() error{
		"get": func() error { _, err := client.GetCidadao(context.Background(), "14202478754"); return err },
		"patch": func() error {
			_, err := client.PatchCidadao(context.Background(), "14202478754", NewSalesforcePatch().Put("email", "a@b.com"))
			return err
		},
		"create": func() error {
			_, err := client.CreateOrUpdateCidadao(context.Background(), &SalesforceCidadaoCreateRequest{CPF: "14202478754", Nome: "Maria"})
			return err
		},
		"exportar": func() error { _, err := client.ExportarCidadao(context.Background(), "14202478754"); return err },
	}
	for name, call := range operations {
		t.Run(name, func(t *testing.T) {
			err := call()
			require.Error(t, err)

			var apiErr *SalesforceAPIError
			require.ErrorAs(t, err, &apiErr)
			assert.Equal(t, http.StatusInternalServerError, apiErr.StatusCode)
			assert.Equal(t, syntheticSalesforceCitizenBody(), apiErr.Body, "the raw body stays available for control flow")

			// Every rendering a logger, a job field or a wrapped error may use.
			wrapped := fmt.Errorf("salesforce patch failed: %w", err)
			for _, text := range []string{
				err.Error(), wrapped.Error(), fmt.Sprintf("%v", err), fmt.Sprintf("%+v", err), fmt.Sprintf("%s", err),
			} {
				assertNoSyntheticSalesforceCitizenData(t, text)
				assert.Contains(t, text, "status 500")
				assert.Contains(t, text, "3f2a9c1e-7b4d-4e8a-9a51-0c6d2e8f1b77")
			}
			assert.Contains(t, err.Error(), fmt.Sprintf("response body: %d bytes", len(syntheticSalesforceCitizenBody())))
			assert.Contains(t, err.Error(), "keys: dataNascimento,email,endereco,nome,telefone1")

			encoded, marshalErr := json.Marshal(apiErr)
			require.NoError(t, marshalErr)
			assertNoSyntheticSalesforceCitizenData(t, string(encoded))
		})
	}
	assert.Equal(t, int32(len(operations)*salesforceHTTPMaxAttempts), atomic.LoadInt32(&calls), "the retry policy is unchanged")
}

func TestSalesforceAPIError_EnvelopeKeepsCodeAndMessage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Correlation-ID", "abc-123")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"errors":[{"code":"DADOS_INVALIDOS","message":"O campo Telefone 1 é obrigatório."}],"nome":"` + syntheticSalesforceNome + `"}`))
	}))
	defer srv.Close()
	client := NewSalesforceClient(srv.URL, time.Second, StaticBearerToken("jwt"))

	_, err := client.GetCidadao(context.Background(), "14202478754")
	require.Error(t, err)
	assert.Equal(t, "salesforce API status 400: DADOS_INVALIDOS (O campo Telefone 1 é obrigatório.) [correlation_id=abc-123]", err.Error())
	assertNoSyntheticSalesforceCitizenData(t, err.Error())
}

func TestSalesforceAPIError_WithoutEnvelopeOrCorrelation(t *testing.T) {
	cases := []struct {
		name string
		body string
		want string
	}{
		{"empty", "", "salesforce API status 502 (response body: 0 bytes)"},
		{"plain text", "Bad Gateway: " + syntheticSalesforceNome, fmt.Sprintf("salesforce API status 502 (response body: %d bytes)", len("Bad Gateway: "+syntheticSalesforceNome))},
		{"json array", `["` + syntheticSalesforceEmail + `"]`, fmt.Sprintf("salesforce API status 502 (response body: %d bytes)", len(`["`+syntheticSalesforceEmail+`"]`))},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusBadGateway)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			client := NewSalesforceClient(srv.URL, time.Second, StaticBearerToken("jwt"))

			_, err := client.GetCidadao(context.Background(), "14202478754")
			require.Error(t, err)
			assert.Equal(t, tc.want, err.Error())
			assertNoSyntheticSalesforceCitizenData(t, err.Error())
		})
	}
}

func TestSalesforceAPIError_ErrorNeverUsesBody(t *testing.T) {
	apiErr := &SalesforceAPIError{StatusCode: 500, Body: syntheticSalesforceCitizenBody()}
	assert.Equal(t, "salesforce API status 500 (response body: 0 bytes)", apiErr.Error())
}

func TestNewSalesforceAPIError_BodyKeysAndCorrelationAreSanitized(t *testing.T) {
	longKey := strings.Repeat("k", salesforceMaxBodyKeyLen+1)
	body := fmt.Sprintf(`{"zeta":1,"alpha":2,%q:"x","%s":"y","11122233344":"z","two words":"w","id.sub-key_1":"v"}`,
		syntheticSalesforceEmail, longKey)

	header := http.Header{}
	header.Set("X-Correlation-Id", "not an id: "+syntheticSalesforceNome)
	header.Set("X-Request-Id", "req-9f1")
	apiErr := newSalesforceAPIError(http.StatusInternalServerError, header, []byte(body))

	assert.Equal(t, []string{"alpha", "id.sub-key_1", "zeta"}, apiErr.BodyKeys)
	assert.Equal(t, "req-9f1", apiErr.CorrelationID, "an upstream text that is not an id is ignored")
	assert.Equal(t, len(body), apiErr.BodyBytes)
	assertNoSyntheticSalesforceCitizenData(t, apiErr.Error())
	assert.NotContains(t, apiErr.Error(), "11122233344")

	manyKeys := make([]string, 0, salesforceMaxBodyKeys+5)
	for i := 0; i < salesforceMaxBodyKeys+5; i++ {
		manyKeys = append(manyKeys, fmt.Sprintf(`"k%02d":1`, i))
	}
	capped := newSalesforceAPIError(http.StatusInternalServerError, nil, []byte("{"+strings.Join(manyKeys, ",")+"}"))
	assert.Len(t, capped.BodyKeys, salesforceMaxBodyKeys)

	tooLong := http.Header{}
	tooLong.Set("X-Correlation-Id", strings.Repeat("a", salesforceMaxCorrelID+1))
	assert.Empty(t, newSalesforceAPIError(http.StatusInternalServerError, tooLong, nil).CorrelationID)
}

func TestDecodeSalesforceCreateResponse_UnexpectedBodyIsNotEchoed(t *testing.T) {
	body := `[` + syntheticSalesforceCitizenBody() + `]`
	_, err := decodeSalesforceCreateResponse([]byte(body))
	require.Error(t, err)
	assertNoSyntheticSalesforceCitizenData(t, err.Error())
	assert.Contains(t, err.Error(), fmt.Sprintf("unexpected body of %d bytes", len(body)))
}

// syntheticSalesforceCPF is the citizen identifier put in the request path of the transport failure
// tests (DEV-1035); no rendering of the resulting error may carry it.
const syntheticSalesforceCPF = "14202478754"

// closedSalesforceServerURL returns the URL of a server that is no longer listening, so every
// request to it fails with "connection refused".
func closedSalesforceServerURL(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	closedURL := srv.URL
	srv.Close()
	return closedURL
}

// salesforceOperationsWithIdentifierInPath runs every client operation whose request path carries
// an identifier of the citizen (CPF, numeroSolicitacao, protocolo) or none at all.
func salesforceOperationsWithIdentifierInPath(client *SalesforceClient) map[string]struct {
	call       func() error
	identifier string
} {
	ctx := context.Background()
	type op = struct {
		call       func() error
		identifier string
	}
	return map[string]op{
		"get": {func() error { _, err := client.GetCidadao(ctx, syntheticSalesforceCPF); return err }, syntheticSalesforceCPF},
		"patch": {func() error {
			_, err := client.PatchCidadao(ctx, syntheticSalesforceCPF, NewSalesforcePatch().Put("email", "a@b.com"))
			return err
		}, syntheticSalesforceCPF},
		"create": {func() error {
			_, err := client.CreateOrUpdateCidadao(ctx, &SalesforceCidadaoCreateRequest{CPF: syntheticSalesforceCPF, Nome: "Maria"})
			return err
		}, ""},
		"exportar":   {func() error { _, err := client.ExportarCidadao(ctx, syntheticSalesforceCPF); return err }, syntheticSalesforceCPF},
		"anonimizar": {func() error { _, err := client.AnonimizarCidadao(ctx, syntheticSalesforceCPF); return err }, syntheticSalesforceCPF},
		"consentimento": {func() error {
			return client.PatchCidadaoConsentimento(ctx, syntheticSalesforceCPF, &SalesforceConsentimentoPatchRequest{Categoria: "PREF_X", Acao: "optin"})
		}, syntheticSalesforceCPF},
		"anonimizacao": {func() error { _, err := client.GetAnonimizacao(ctx, "SOL-"+syntheticSalesforceCPF); return err }, syntheticSalesforceCPF},
		"chamados":     {func() error { _, err := client.ListChamados(ctx); return err }, ""},
		"chamado":      {func() error { _, err := client.GetChamado(ctx, "PROTO-"+syntheticSalesforceCPF); return err }, syntheticSalesforceCPF},
	}
}

func TestSalesforceClient_TransportError_KeepsRequestURLOutOfTheError(t *testing.T) {
	client := NewSalesforceClient(closedSalesforceServerURL(t), time.Second, StaticBearerToken("jwt"))

	for name, op := range salesforceOperationsWithIdentifierInPath(client) {
		t.Run(name, func(t *testing.T) {
			err := op.call()
			require.Error(t, err)

			// Every rendering a logger, a job field or a wrapped error may use.
			wrapped := fmt.Errorf("salesforce patch failed: %w", err)
			for _, text := range []string{
				err.Error(), wrapped.Error(), fmt.Sprintf("%v", err), fmt.Sprintf("%+v", err), fmt.Sprintf("%s", err),
			} {
				if op.identifier != "" {
					assert.NotContains(t, text, op.identifier)
				}
				assert.NotContains(t, text, "/api/private", "the request URL must not reach the error")
				assert.NotContains(t, text, "http://")
				assert.Contains(t, text, "failed to execute salesforce request")
				assert.Contains(t, text, "connection refused", "the cause stays")
			}
		})
	}
}

func TestSalesforceClient_TransportError_RetryPolicyIsUnchanged(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = ln.Close() }()
	var accepted int32
	go func() {
		for {
			conn, acceptErr := ln.Accept()
			if acceptErr != nil {
				return
			}
			atomic.AddInt32(&accepted, 1)
			_ = conn.Close() // the client sees EOF instead of a response
		}
	}()

	client := NewSalesforceClient("http://"+ln.Addr().String(), time.Second, StaticBearerToken("jwt"))
	_, err = client.GetCidadao(context.Background(), syntheticSalesforceCPF)
	require.Error(t, err)
	assert.Equal(t, int32(salesforceHTTPMaxAttempts), atomic.LoadInt32(&accepted), "a transport failure is retried up to the attempt limit")
	assert.True(t, isSalesforceHTTPRetryable(err))
	assert.NotContains(t, err.Error(), syntheticSalesforceCPF)
	assert.NotContains(t, err.Error(), "/api/private")
	// The text of a connection the server closed varies with timing (EOF, connection reset by peer,
	// "server closed idle connection"): only the operation prefix and a non-empty cause are stable.
	var transportErr *SalesforceTransportError
	require.ErrorAs(t, err, &transportErr)
	assert.Equal(t, http.MethodGet, transportErr.Method)
	require.Error(t, transportErr.Err)
	assert.True(t, strings.HasPrefix(err.Error(), "failed to execute salesforce request: GET: "), "unexpected text: %s", err.Error())
}

// blockingSalesforceServer answers no request until the test ends and counts the requests it got.
func blockingSalesforceServer(t *testing.T, calls *int32) *httptest.Server {
	t.Helper()
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(calls, 1)
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(func() {
		close(release)
		srv.Close()
	})
	return srv
}

func TestSalesforceClient_TransportError_ClientTimeoutKeepsCauseAndRetries(t *testing.T) {
	var calls int32
	srv := blockingSalesforceServer(t, &calls)
	client := NewSalesforceClient(srv.URL, 150*time.Millisecond, StaticBearerToken("jwt"))

	_, err := client.GetCidadao(context.Background(), syntheticSalesforceCPF)
	require.Error(t, err)

	assert.ErrorIs(t, err, context.DeadlineExceeded)
	var netErr net.Error
	require.ErrorAs(t, err, &netErr)
	assert.True(t, netErr.Timeout())
	assert.True(t, isSalesforceHTTPRetryable(err))
	// The handler of an attempt may run a moment after the client gave up on it.
	assert.Eventually(t, func() bool { return atomic.LoadInt32(&calls) == int32(salesforceHTTPMaxAttempts) },
		3*time.Second, 10*time.Millisecond, "a timeout is retried up to the attempt limit")
	assert.NotContains(t, err.Error(), syntheticSalesforceCPF)
	assert.NotContains(t, err.Error(), "/api/private")
	assert.Contains(t, err.Error(), "deadline exceeded")
}

func TestSalesforceClient_TransportError_ContextDeadlineKeepsCause(t *testing.T) {
	var calls int32
	srv := blockingSalesforceServer(t, &calls)
	client := NewSalesforceClient(srv.URL, time.Minute, StaticBearerToken("jwt"))
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	_, err := client.PatchCidadao(ctx, syntheticSalesforceCPF, NewSalesforcePatch().Put("email", "a@b.com"))
	require.Error(t, err)

	assert.ErrorIs(t, err, context.DeadlineExceeded)
	assert.NotContains(t, err.Error(), syntheticSalesforceCPF)
	assert.NotContains(t, err.Error(), "/api/private")
}

func TestSalesforceClient_InvalidBaseURLKeepsRequestURLOutOfTheError(t *testing.T) {
	client := NewSalesforceClient("https://sf host", time.Second, StaticBearerToken("jwt"))

	_, err := client.GetCidadao(context.Background(), syntheticSalesforceCPF)
	require.Error(t, err)

	assert.Contains(t, err.Error(), "failed to create salesforce request")
	assert.Contains(t, err.Error(), "invalid character")
	assert.NotContains(t, err.Error(), syntheticSalesforceCPF)
	assert.NotContains(t, err.Error(), "/api/private")
	assert.NotContains(t, err.Error(), "sf host")
	assert.False(t, isSalesforceHTTPRetryable(err), "a request that cannot be built is not retried")
	assert.False(t, errors.Is(err, context.DeadlineExceeded))
}

func TestSalesforceClient_TransportError_IsTypedAndKeepsMethodAndCause(t *testing.T) {
	client := NewSalesforceClient(closedSalesforceServerURL(t), time.Second, StaticBearerToken("jwt"))
	cases := []struct {
		name   string
		method string
		call   func() error
	}{
		{"get", http.MethodGet, func() error { _, err := client.GetCidadao(context.Background(), syntheticSalesforceCPF); return err }},
		{"patch", http.MethodPatch, func() error {
			_, err := client.PatchCidadao(context.Background(), syntheticSalesforceCPF, NewSalesforcePatch().Put("email", "a@b.com"))
			return err
		}},
		{"anonimizar", http.MethodPost, func() error {
			_, err := client.AnonimizarCidadao(context.Background(), syntheticSalesforceCPF)
			return err
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.call()
			require.Error(t, err)

			var transportErr *SalesforceTransportError
			require.ErrorAs(t, err, &transportErr)
			assert.Equal(t, tc.method, transportErr.Method)
			assert.True(t, isSalesforceHTTPRetryable(err))

			var apiErr *SalesforceAPIError
			assert.False(t, errors.As(err, &apiErr), "no HTTP response was received")

			var opErr *net.OpError
			require.ErrorAs(t, err, &opErr, "the cause is reachable through Unwrap")
			assert.True(t, strings.HasPrefix(err.Error(), "failed to execute salesforce request: "+tc.method+": dial tcp "),
				"unexpected text: %s", err.Error())
			assert.True(t, strings.HasSuffix(err.Error(), "connect: connection refused"),
				"unexpected text: %s", err.Error())
		})
	}
}

func TestWithoutRequestURL(t *testing.T) {
	cause := errors.New("connection refused")
	urlErr := &url.Error{Op: "Get", URL: "http://sf.example/api/private/cidadao/" + syntheticSalesforceCPF, Err: cause}

	assert.Same(t, cause, withoutRequestURL(urlErr))
	assert.Same(t, cause, withoutRequestURL(fmt.Errorf("outer: %w", urlErr)), "a wrapped *url.Error is found too")

	plain := errors.New("not a url error")
	assert.Same(t, plain, withoutRequestURL(plain))

	empty := withoutRequestURL(&url.Error{Op: "Get", URL: "http://sf.example/" + syntheticSalesforceCPF})
	require.Error(t, empty)
	assert.NotContains(t, empty.Error(), syntheticSalesforceCPF)
}

func TestSalesforceAPIError_EnvelopeCodeAndMessageAreBounded(t *testing.T) {
	longCode := strings.Repeat("C", salesforceMaxErrorCodeLen*4)
	longMessage := strings.Repeat("ç", salesforceMaxErrorMessageLen*100) // multi-byte runes: cut on a rune boundary
	body, err := json.Marshal(SalesforceErrorBody{Errors: []SalesforceFieldError{{Code: longCode, Message: longMessage}}})
	require.NoError(t, err)

	apiErr := newSalesforceAPIError(http.StatusBadRequest, nil, body)
	text := apiErr.Error()

	assert.Equal(t, fmt.Sprintf("salesforce API status 400: %s... (%s...)",
		strings.Repeat("C", salesforceMaxErrorCodeLen), strings.Repeat("ç", salesforceMaxErrorMessageLen)), text)
	assert.True(t, utf8.ValidString(text))
	assert.Equal(t, longCode, apiErr.Errors[0].Code, "the envelope is kept whole for control flow and the proxy")
	assert.Equal(t, longMessage, apiErr.Errors[0].Message)

	atLimit := &SalesforceAPIError{StatusCode: 400, Errors: []SalesforceFieldError{{
		Code:    strings.Repeat("C", salesforceMaxErrorCodeLen),
		Message: strings.Repeat("m", salesforceMaxErrorMessageLen),
	}}}
	assert.NotContains(t, atLimit.Error(), "...", "a value at the limit is not cut")
}
