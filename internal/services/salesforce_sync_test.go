package services

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prefeitura-rio/app-rmi/internal/clients"
	"github.com/prefeitura-rio/app-rmi/internal/config"
	"github.com/prefeitura-rio/app-rmi/internal/models"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

func TestShouldEnqueueSalesforcePush(t *testing.T) {
	assert.False(t, shouldEnqueueSalesforcePush(nil))
	assert.False(t, shouldEnqueueSalesforcePush(&SyncJob{Type: "self_declared_email", Origin: SyncOriginSalesforce}))
	assert.False(t, shouldEnqueueSalesforcePush(&SyncJob{Type: "phone_mapping"}))
	assert.True(t, shouldEnqueueSalesforcePush(&SyncJob{Type: "self_declared_email"}))
	assert.True(t, shouldEnqueueSalesforcePush(&SyncJob{Type: "citizen"}))
	assert.True(t, shouldEnqueueSalesforcePush(&SyncJob{Type: "self_declared_genero"}))
	assert.False(t, shouldEnqueueSalesforcePush(&SyncJob{Type: "user_config"}))
	assert.True(t, shouldEnqueueSalesforcePush(&SyncJob{Type: "user_config", SalesforcePush: true}))
	assert.False(t, shouldEnqueueSalesforcePush(&SyncJob{Type: "user_config", SalesforcePush: true, Origin: SyncOriginSalesforce}))
}

func TestBuildSalesforceSnapshotPatch_AvatarURL(t *testing.T) {
	avatarID := "68c032d1c676a026198725fd"
	empty := ""
	active := &models.Avatar{URL: "https://storage.googleapis.com/bucket/avatars/avatar26.png"}

	tests := []struct {
		name      string
		uc        *models.UserConfig
		avatar    *models.Avatar
		wantKey   bool
		wantValue any
	}{
		{name: "no user_config leaves Salesforce untouched", uc: nil, avatar: nil, wantKey: false},
		{name: "chosen active avatar sends its URL", uc: &models.UserConfig{AvatarID: &avatarID}, avatar: active, wantKey: true, wantValue: active.URL},
		{name: "avatar removed clears", uc: &models.UserConfig{AvatarID: nil}, avatar: nil, wantKey: true, wantValue: nil},
		{name: "empty avatar id clears", uc: &models.UserConfig{AvatarID: &empty}, avatar: nil, wantKey: true, wantValue: nil},
		{name: "avatar no longer active clears", uc: &models.UserConfig{AvatarID: &avatarID}, avatar: nil, wantKey: true, wantValue: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fields := buildSalesforceSnapshotPatch(nil, nil, tt.uc, tt.avatar, false, false).Fields()
			value, ok := fields["avatarUrl"]
			require.Equal(t, tt.wantKey, ok)
			if tt.wantKey {
				assert.Equal(t, tt.wantValue, value)
			}
		})
	}

	req := buildSalesforceCreate(nil, nil, &models.UserConfig{AvatarID: &avatarID}, active, false, false, SalesforceContaOrigem)
	assert.Equal(t, active.URL, req.AvatarURL)
}

func TestHandleSalesforcePushJob_SendsActiveAvatarURL(t *testing.T) {
	worker, _, cleanup := setupSyncWorkerTest(t)
	defer cleanup()

	prevAvatars := config.AppConfig.AvatarsCollection
	config.AppConfig.AvatarsCollection = "test_avatars"
	defer func() {
		_ = worker.mongo.Collection("test_avatars").Drop(context.Background())
		config.AppConfig.AvatarsCollection = prevAvatars
	}()

	ctx := context.Background()
	activeAvatar := models.Avatar{ID: primitive.NewObjectID(), URL: "https://storage.googleapis.com/bucket/avatars/avatar12.png", IsActive: true}
	inactiveAvatar := models.Avatar{ID: primitive.NewObjectID(), URL: "https://storage.googleapis.com/bucket/avatars/avatar13.png", IsActive: false}
	_, err := worker.mongo.Collection("test_avatars").InsertMany(ctx, []interface{}{activeAvatar, inactiveAvatar})
	require.NoError(t, err)

	tests := []struct {
		name      string
		avatarID  string
		wantValue any
	}{
		{name: "active avatar", avatarID: activeAvatar.ID.Hex(), wantValue: activeAvatar.URL},
		{name: "inactive avatar", avatarID: inactiveAvatar.ID.Hex(), wantValue: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cpf := "14202478754"
			_ = worker.mongo.Collection(config.AppConfig.UserConfigCollection).Drop(ctx)
			avatarID := tt.avatarID
			_, err := worker.mongo.Collection(config.AppConfig.UserConfigCollection).InsertOne(ctx, models.UserConfig{CPF: cpf, AvatarID: &avatarID})
			require.NoError(t, err)

			var body map[string]any
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPatch {
					w.WriteHeader(http.StatusMethodNotAllowed)
					return
				}
				_ = json.NewDecoder(r.Body).Decode(&body)
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"cpf":"14202478754","accountId":"001abc"}`))
			}))
			defer srv.Close()
			worker.SetSalesforceClient(clients.NewSalesforceClient(srv.URL, time.Second, clients.StaticBearerToken("jwt")))

			err = worker.handleSalesforcePushJob(ctx, &SyncJob{
				Type:        SalesforcePushQueue,
				Key:         cpf,
				BearerToken: "jwt",
				Data:        SalesforcePushPayload{CPF: cpf, BearerToken: "jwt"},
			})
			require.NoError(t, err)
			value, ok := body["avatarUrl"]
			require.True(t, ok, "avatarUrl must be sent when user_config exists")
			assert.Equal(t, tt.wantValue, value)
		})
	}
}

func TestMapRMIGeneroToSalesforce(t *testing.T) {
	assert.Equal(t, "Homem_cisgenero", mapRMIGeneroToSalesforce("Homem cisgênero"))
	assert.Equal(t, "Mulher_cisgenero", mapRMIGeneroToSalesforce("Mulher cisgênero"))
	assert.Equal(t, "Homem_transgenero", mapRMIGeneroToSalesforce("Homem transgênero"))
	assert.Equal(t, "Mulher_transgenero", mapRMIGeneroToSalesforce("Mulher transgênero"))
	assert.Equal(t, "Nao_binario", mapRMIGeneroToSalesforce("Não binário"))
	assert.Equal(t, "Outro_Prefere_nao_informar", mapRMIGeneroToSalesforce("Prefiro não informar"))
	assert.Equal(t, "Outro_Prefere_nao_informar", mapRMIGeneroToSalesforce("Outro"))
	assert.Equal(t, "Homem_cisgenero", mapRMIGeneroToSalesforce("Homem_cisgenero"))
	assert.Equal(t, "", mapRMIGeneroToSalesforce("valor inventado"))
}

func TestMapSalesforceGeneroToRMI(t *testing.T) {
	assert.Equal(t, "Homem cisgênero", mapSalesforceGeneroToRMI("Homem_cisgenero"))
	assert.Equal(t, "Mulher cisgênero", mapSalesforceGeneroToRMI("Mulher_cisgenero"))
	assert.Equal(t, "Homem transgênero", mapSalesforceGeneroToRMI("Homem_transgenero"))
	assert.Equal(t, "Mulher transgênero", mapSalesforceGeneroToRMI("Mulher_transgenero"))
	assert.Equal(t, "Não binário", mapSalesforceGeneroToRMI("Nao_binario"))
	assert.Equal(t, "Prefiro não informar", mapSalesforceGeneroToRMI("Outro_Prefere_nao_informar"))
	assert.Equal(t, "", mapSalesforceGeneroToRMI("Desconhecido"))
}

func TestMapRMIRacaToSalesforce(t *testing.T) {
	assert.Equal(t, "Parda", mapRMIRacaToSalesforce("parda"))
	assert.Equal(t, "Branca", mapRMIRacaToSalesforce("branca"))
	assert.Equal(t, "Preta", mapRMIRacaToSalesforce("preta"))
	assert.Equal(t, "Amarela", mapRMIRacaToSalesforce("amarela"))
	assert.Equal(t, "Indigena", mapRMIRacaToSalesforce("indigena"))
	assert.Equal(t, "Outra", mapRMIRacaToSalesforce("outra"))
	assert.Equal(t, "", mapRMIRacaToSalesforce(""))
}

func TestMapRMIEscolaridadeToSalesforce(t *testing.T) {
	assert.Equal(t, "Pos Graduacao", mapRMIEscolaridadeToSalesforce("Pós Graduação"))
	assert.Equal(t, "Medio incompleto", mapRMIEscolaridadeToSalesforce("Médio incompleto"))
	assert.Equal(t, "Medio completo", mapRMIEscolaridadeToSalesforce("Médio completo"))
	assert.Equal(t, "Superior completo", mapRMIEscolaridadeToSalesforce("Superior completo"))
	assert.Equal(t, "Fundamental incompleto", mapRMIEscolaridadeToSalesforce("Fundamental incompleto"))
	assert.Equal(t, "Pos Graduacao", mapRMIEscolaridadeToSalesforce("Pos Graduacao"))
	assert.Equal(t, "", mapRMIEscolaridadeToSalesforce("valor inventado"))
}

func TestMapSalesforceEscolaridadeToRMI(t *testing.T) {
	assert.Equal(t, "Pós Graduação", mapSalesforceEscolaridadeToRMI("Pos Graduacao"))
	assert.Equal(t, "Médio incompleto", mapSalesforceEscolaridadeToRMI("Medio incompleto"))
	assert.Equal(t, "Médio completo", mapSalesforceEscolaridadeToRMI("Medio completo"))
	assert.Equal(t, "Pós Graduação", mapSalesforceEscolaridadeToRMI("Pós Graduação"))
	assert.Equal(t, "", mapSalesforceEscolaridadeToRMI("Desconhecido"))
}

func TestMapRMIRendaFamiliarToSalesforce(t *testing.T) {
	assert.Equal(t, "2 a 3 salarios minimos", mapRMIRendaFamiliarToSalesforce("2 a 3 salários mínimos"))
	assert.Equal(t, "Menos de 1 salario minimo", mapRMIRendaFamiliarToSalesforce("Menos de 1 salário mínimo"))
	assert.Equal(t, "Mais de 5 salarios minimos", mapRMIRendaFamiliarToSalesforce("Mais de 5 salários mínimos"))
	assert.Equal(t, "1 a 2 salarios minimos", mapRMIRendaFamiliarToSalesforce("1 a 2 salarios minimos"))
	assert.Equal(t, "", mapRMIRendaFamiliarToSalesforce("valor inventado"))
}

func TestMapSalesforceRendaFamiliarToRMI(t *testing.T) {
	assert.Equal(t, "2 a 3 salários mínimos", mapSalesforceRendaFamiliarToRMI("2 a 3 salarios minimos"))
	assert.Equal(t, "Menos de 1 salário mínimo", mapSalesforceRendaFamiliarToRMI("Menos de 1 salario minimo"))
	assert.Equal(t, "2 a 3 salários mínimos", mapSalesforceRendaFamiliarToRMI("2 a 3 salários mínimos"))
	assert.Equal(t, "", mapSalesforceRendaFamiliarToRMI("Desconhecido"))
}

func TestMapRMIDeficienciaToSalesforce(t *testing.T) {
	assert.Equal(t, "Nao sou pessoa com deficiencia", mapRMIDeficienciaToSalesforce("Não sou pessoa com deficiência"))
	assert.Equal(t, "Fisica", mapRMIDeficienciaToSalesforce("Física"))
	assert.Equal(t, "Transtorno do Espectro Autista", mapRMIDeficienciaToSalesforce("Transtorno do Espectro Autista"))
	assert.Equal(t, "Mental (psicossocial)", mapRMIDeficienciaToSalesforce("Mental (psicossocial)"))
	assert.Equal(t, "Fisica", mapRMIDeficienciaToSalesforce("Fisica"))
	assert.Equal(t, "", mapRMIDeficienciaToSalesforce("valor inventado"))
}

func TestMapSalesforceDeficienciaToRMI(t *testing.T) {
	assert.Equal(t, "Não sou pessoa com deficiência", mapSalesforceDeficienciaToRMI("Nao sou pessoa com deficiencia"))
	assert.Equal(t, "Física", mapSalesforceDeficienciaToRMI("Fisica"))
	assert.Equal(t, "Não sou pessoa com deficiência", mapSalesforceDeficienciaToRMI("Não sou pessoa com deficiência"))
	assert.Equal(t, "", mapSalesforceDeficienciaToRMI("Desconhecido"))
}

func TestMapSalesforceCidadaoToSelfDeclared(t *testing.T) {
	cidadao := &clients.SalesforceCidadao{
		Email:     "maria@test.com",
		Telefone1: "5521988888888",
		Genero:    "Mulher_cisgenero",
		Raca:      "Parda",
		Endereco: &clients.SalesforceEndereco{
			Logradouro: "Rua A",
			Cidade:     "Rio de Janeiro",
			Estado:     "RJ",
			CEP:        "20000000",
		},
		NomeExibicao: "Maria",
	}
	set := mapSalesforceCidadaoToSelfDeclared(cidadao)
	require.Contains(t, set, "email")
	require.Contains(t, set, "telefone")
	require.Contains(t, set, "endereco")
	require.Contains(t, set, "genero")
	require.Contains(t, set, "raca")
	require.Contains(t, set, "nome_exibicao")

	genero, ok := set["genero"].(*string)
	require.True(t, ok)
	assert.Equal(t, "Mulher cisgênero", *genero)

	raca, ok := set["raca"].(*string)
	require.True(t, ok)
	assert.Equal(t, "parda", *raca)
}

func TestMapSalesforceConsentimentoToOptIn(t *testing.T) {
	optIn, cats := mapSalesforceConsentimentoToOptIn([]clients.SalesforceConsentimento{
		{Categoria: "Comunicacao", Status: "IN"},
		{Categoria: "Marketing", Acao: "optout", Motivo: "nao quero"},
	})
	assert.True(t, optIn)
	assert.True(t, cats["Comunicacao"])
	assert.False(t, cats["Marketing"])
}

func TestNormalizeSalesforceWebhookEvento(t *testing.T) {
	assert.Equal(t, SalesforceWebhookEventAtualizacao, NormalizeSalesforceWebhookEvento(""))
	assert.Equal(t, SalesforceWebhookEventAtualizacao, NormalizeSalesforceWebhookEvento("atualizacao"))
	assert.Equal(t, SalesforceWebhookEventAnonimizacao, NormalizeSalesforceWebhookEvento("anonimizacao"))
	assert.Equal(t, "", NormalizeSalesforceWebhookEvento("foo"))
}

func TestBuildSalesforceSnapshotPatch(t *testing.T) {
	nome := "Maria Silva"
	email := "maria@test.com"
	genero := "Homem cisgênero"
	raca := "parda"
	escolaridade := "Pós Graduação"
	renda := "2 a 3 salários mínimos"
	deficiencia := "Não sou pessoa com deficiência"
	ddi, ddd, valor := "55", "21", "988888888"

	citizen := &models.Citizen{
		CPF:  "14202478754",
		Nome: &nome,
	}
	sd := &models.SelfDeclaredData{
		CPF:           "14202478754",
		Genero:        &genero,
		Raca:          &raca,
		Escolaridade:  &escolaridade,
		RendaFamiliar: &renda,
		Deficiencia:   &deficiencia,
		Email: &models.Email{
			Principal: &models.EmailPrincipal{Valor: &email},
		},
		Telefone: &models.Telefone{
			Principal: &models.TelefonePrincipal{DDI: &ddi, DDD: &ddd, Valor: &valor},
		},
		Idioma: []string{"Portugues_Brasil"},
	}

	patch := buildSalesforceSnapshotPatch(citizen, sd, nil, nil, true, true)
	fields := patch.Fields()
	assert.Equal(t, "maria@test.com", fields["email"])
	assert.Equal(t, "5521988888888", fields["telefone1"])
	assert.Equal(t, "Homem_cisgenero", fields["genero"])
	assert.Equal(t, "Parda", fields["raca"])
	assert.Equal(t, "Pos Graduacao", fields["escolaridade"])
	assert.Equal(t, "2 a 3 salarios minimos", fields["rendaFamiliar"])
	assert.Equal(t, "Nao sou pessoa com deficiencia", fields["deficiencia"])
	assert.Equal(t, "Maria", fields["primeiroNome"])
	assert.Equal(t, "Maria Silva", fields["nome"])
	assert.Equal(t, []string{"Portugues_Brasil"}, fields["idioma"])
	assert.Equal(t, SalesforceContaOrigem, fields["contaOrigem"])
	assert.NotContains(t, fields, "telefone2")
	assert.NotContains(t, fields, "endereco")
	assert.NotContains(t, fields, "nomeSocial")
	assert.NotContains(t, fields, "cidade")
	for k, v := range fields {
		assert.NotNil(t, v, k)
	}
}

func TestBuildSalesforceSnapshotPatch_OmitsIdiomaWhenUnset(t *testing.T) {
	sd := &models.SelfDeclaredData{CPF: "14202478754"}
	patch := buildSalesforceSnapshotPatch(nil, sd, nil, nil, false, true)
	fields := patch.Fields()
	assert.NotContains(t, fields, "idioma")
	assert.NotContains(t, fields, "isTourist")
}

func TestBuildSalesforceSnapshotPatch_IncludesConsentimentoFromUserConfig(t *testing.T) {
	uc := &models.UserConfig{
		CPF: "14202478754",
		SalesforceConsentimentos: map[string]models.SalesforceConsentimentoEntry{
			"PREF_X|Portal Pref.Rio": {
				Categoria: "PREF_X",
				Status:    "IN",
				Canal:     "Portal Pref.Rio",
				OptIn:     true,
			},
		},
	}
	patch := buildSalesforceSnapshotPatch(nil, nil, uc, nil, false, false)
	fields := patch.Fields()
	items, ok := fields["consentimento"].([]clients.SalesforceConsentimento)
	require.True(t, ok)
	require.Len(t, items, 1)
	assert.Equal(t, "PREF_X", items[0].Categoria)
	assert.Equal(t, "IN", items[0].Status)
}

func TestBuildSalesforceSnapshotPatch_MirrorsTelefonePrincipal(t *testing.T) {
	ddi, ddd, valor := "55", "21", "988888888"
	sd := &models.SelfDeclaredData{
		CPF: "02075979600",
		Telefone: &models.Telefone{
			Principal: &models.TelefonePrincipal{DDI: &ddi, DDD: &ddd, Valor: &valor},
		},
	}
	patch := buildSalesforceSnapshotPatch(nil, sd, nil, nil, false, true)
	fields := patch.Fields()
	assert.Equal(t, "5521988888888", fields["telefone1"])
	assert.Equal(t, "5521988888888", fields["telefonePrincipal"])
}

func TestBuildSalesforceSnapshotPatch_OmitsAbsentSelfDeclaredFields(t *testing.T) {
	genero := "Homem cisgênero"
	sd := &models.SelfDeclaredData{
		CPF:    "14202478754",
		Genero: &genero,
	}
	patch := buildSalesforceSnapshotPatch(nil, sd, nil, nil, false, true)
	fields := patch.Fields()
	assert.Equal(t, "Homem_cisgenero", fields["genero"])
	assert.NotContains(t, fields, "escolaridade")
	assert.NotContains(t, fields, "email")
	assert.NotContains(t, fields, "telefone1")
	assert.NotContains(t, fields, "raca")
	assert.NotContains(t, fields, "endereco")

	sd.Genero = nil
	patch = buildSalesforceSnapshotPatch(nil, sd, nil, nil, false, true)
	fields = patch.Fields()
	assert.NotContains(t, fields, "genero")
}

func TestBuildSalesforceSnapshotPatch_ClearsExplicitEmpty(t *testing.T) {
	empty := ""
	ddi, ddd, valor := "55", "21", "988888888"
	sd := &models.SelfDeclaredData{
		CPF:    "14202478754",
		Genero: &empty,
		Email:  &models.Email{Principal: &models.EmailPrincipal{Valor: nil}},
		Telefone: &models.Telefone{
			Principal:   &models.TelefonePrincipal{DDI: &ddi, DDD: &ddd, Valor: &valor},
			Alternativo: []models.TelefoneAlternativo{{Valor: &empty}},
		},
		Endereco: &models.Endereco{Principal: &models.EnderecoPrincipal{}},
	}
	patch := buildSalesforceSnapshotPatch(nil, sd, nil, nil, false, true)
	raw, err := json.Marshal(patch)
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"genero":null`)
	assert.Contains(t, string(raw), `"email":null`)
	assert.Contains(t, string(raw), `"telefone1":"5521988888888"`)
	assert.Contains(t, string(raw), `"telefone2":null`)
	assert.Contains(t, string(raw), `"endereco":null`)
	assert.NotContains(t, string(raw), `"telefone3"`)
}

func TestBuildSalesforceSnapshotPatch_UsesCitizenWhenSelfDeclaredLacksField(t *testing.T) {
	nome := "Maria Silva"
	raca := "branca"
	ddi, ddd, valor := "55", "21", "988888888"
	citizen := &models.Citizen{
		CPF:  "14202478754",
		Nome: &nome,
		Raca: &raca,
		Telefone: &models.Telefone{
			Principal: &models.TelefonePrincipal{DDI: &ddi, DDD: &ddd, Valor: &valor},
		},
	}
	sd := &models.SelfDeclaredData{CPF: "14202478754"}
	patch := buildSalesforceSnapshotPatch(citizen, sd, nil, nil, true, true)
	fields := patch.Fields()
	assert.Equal(t, "Branca", fields["raca"])
	assert.Equal(t, "5521988888888", fields["telefone1"])
	assert.Equal(t, "Maria Silva", fields["nome"])
	assert.NotContains(t, fields, "genero")
	assert.NotContains(t, fields, "email")
}

func TestBuildSalesforceSnapshotPatch_OmitsWhenNoMongoDoc(t *testing.T) {
	patch := buildSalesforceSnapshotPatch(nil, nil, nil, nil, false, false)
	fields := patch.Fields()
	assert.NotContains(t, fields, "genero")
	assert.NotContains(t, fields, "email")
	assert.Equal(t, SalesforceContaOrigem, fields["contaOrigem"])
}

func TestHandleSalesforcePushJob_PatchThenCreateOn404(t *testing.T) {
	worker, _, cleanup := setupSyncWorkerTest(t)
	defer cleanup()

	if config.AppConfig.CitizenCollection == "" {
		config.AppConfig.CitizenCollection = "citizens"
	}
	if config.AppConfig.SelfDeclaredCollection == "" {
		config.AppConfig.SelfDeclaredCollection = "self_declared"
	}

	var patchCalled, createCalled bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPatch:
			patchCalled = true
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"errors":[{"code":"NAO_ENCONTRADO","message":"not found"}]}`))
		case http.MethodPost:
			createCalled = true
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"status":"created","accountId":"001abc"}`))
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer srv.Close()
	worker.SetSalesforceClient(clients.NewSalesforceClient(srv.URL, time.Second, clients.StaticBearerToken("jwt")))

	nome := "Joao"
	_, err := worker.mongo.Collection(config.AppConfig.CitizenCollection).InsertOne(context.Background(), models.Citizen{
		CPF:  "14202478754",
		Nome: &nome,
	})
	require.NoError(t, err)

	job := &SyncJob{
		ID:          "job-1",
		Type:        SalesforcePushQueue,
		Key:         "14202478754",
		Collection:  SalesforcePushQueue,
		BearerToken: "jwt",
		Data:        SalesforcePushPayload{CPF: "14202478754", BearerToken: "jwt"},
	}
	err = worker.handleSalesforcePushJob(context.Background(), job)
	require.NoError(t, err)
	assert.True(t, patchCalled)
	assert.True(t, createCalled)
}

func TestHandleSalesforcePushJob_PatchConflictIsSuccess(t *testing.T) {
	worker, _, cleanup := setupSyncWorkerTest(t)
	defer cleanup()

	if config.AppConfig.CitizenCollection == "" {
		config.AppConfig.CitizenCollection = "citizens"
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPatch:
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"errors":[{"code":"CONFLICT","message":"já no status"}]}`))
		case http.MethodGet:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"cpf":"14202478754","accountId":"001already"}`))
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer srv.Close()
	worker.SetSalesforceClient(clients.NewSalesforceClient(srv.URL, time.Second, clients.StaticBearerToken("jwt")))
	nome := "Joao"
	_, err := worker.mongo.Collection(config.AppConfig.CitizenCollection).InsertOne(context.Background(), models.Citizen{
		CPF:  "14202478754",
		Nome: &nome,
	})
	require.NoError(t, err)

	err = worker.handleSalesforcePushJob(context.Background(), &SyncJob{
		Type:        SalesforcePushQueue,
		Key:         "14202478754",
		BearerToken: "jwt",
		Data:        SalesforcePushPayload{CPF: "14202478754", BearerToken: "jwt"},
	})
	require.NoError(t, err)
}

func TestEnqueueSalesforceConsentimentoMirror(t *testing.T) {
	worker, _, cleanup := setupSyncWorkerTest(t)
	defer cleanup()

	require.NoError(t, EnqueueSalesforceConsentimentoMirror(context.Background(), nil, "11144477735", &clients.SalesforceConsentimentoPatchRequest{
		Categoria: "PREF_Lembrete_Pagamento",
		Acao:      "optin",
	}))

	require.NoError(t, EnqueueSalesforceConsentimentoMirror(context.Background(), worker.redis, "11144477735", &clients.SalesforceConsentimentoPatchRequest{
		Categoria: "PREF_Lembrete_Pagamento",
		Acao:      "optin",
	}))
	n, err := worker.redis.LLen(context.Background(), syncQueueKey(SalesforceSyncQueue)).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(1), n)
}

func TestHandleSalesforceSyncJob_AppliesSelfDeclared(t *testing.T) {
	worker, _, cleanup := setupSyncWorkerTest(t)
	defer cleanup()

	if config.AppConfig.SelfDeclaredCollection == "" {
		config.AppConfig.SelfDeclaredCollection = "self_declared"
	}
	if config.AppConfig.UserConfigCollection == "" {
		config.AppConfig.UserConfigCollection = "user_config"
	}

	cpf := "14202478754"
	dados, err := json.Marshal(map[string]interface{}{
		"accountId": "001x",
		"email":     "sf@test.com",
		"genero":    "Homem_cisgenero",
		"raca":      "Parda",
		"consentimento": []clients.SalesforceConsentimento{
			{Categoria: "Comunicacao", Status: "IN"},
		},
	})
	require.NoError(t, err)

	job := &SyncJob{
		ID:         "job-sf-sync",
		Type:       SalesforceSyncQueue,
		Key:        cpf,
		Collection: SalesforceSyncQueue,
		Origin:     SyncOriginSalesforce,
		Data: SalesforceSyncPayload{
			CPF:    cpf,
			Evento: SalesforceWebhookEventAtualizacao,
			Dados:  dados,
		},
	}

	require.NoError(t, worker.handleSalesforceSyncJob(context.Background(), job))

	var sd models.SelfDeclaredData
	require.NoError(t, worker.mongo.Collection(config.AppConfig.SelfDeclaredCollection).FindOne(context.Background(), bson.M{"cpf": cpf}).Decode(&sd))
	require.NotNil(t, sd.Email)
	require.NotNil(t, sd.Email.Principal)
	require.NotNil(t, sd.Email.Principal.Valor)
	assert.Equal(t, "sf@test.com", *sd.Email.Principal.Valor)
	require.NotNil(t, sd.Genero)
	assert.Equal(t, "Homem cisgênero", *sd.Genero)
	require.NotNil(t, sd.Raca)
	assert.Equal(t, "parda", *sd.Raca)
}

func TestHandleSalesforceSyncJob_DoesNotWriteCanonicalCitizen(t *testing.T) {
	worker, _, cleanup := setupSyncWorkerTest(t)
	defer cleanup()

	if config.AppConfig.CitizenCollection == "" {
		config.AppConfig.CitizenCollection = "citizens"
	}
	if config.AppConfig.SelfDeclaredCollection == "" {
		config.AppConfig.SelfDeclaredCollection = "self_declared"
	}

	cpf := "14202478754"
	job := &SyncJob{
		ID:         "job-sf-citizen",
		Type:       SalesforceSyncQueue,
		Key:        cpf,
		Collection: SalesforceSyncQueue,
		Origin:     SyncOriginSalesforce,
		Data: SalesforceSyncPayload{
			CPF:    cpf,
			Evento: SalesforceWebhookEventAtualizacao,
			Dados:  json.RawMessage(`{"nome":"João Silva","nomeSocial":"João","dataNascimento":"1990-05-15","nacionalidade":"Brasil"}`),
		},
	}
	require.NoError(t, worker.handleSalesforceSyncJob(context.Background(), job))

	var citizen models.Citizen
	err := worker.mongo.Collection(config.AppConfig.CitizenCollection).
		FindOne(context.Background(), bson.M{"cpf": cpf}).Decode(&citizen)
	require.Error(t, err)
	assert.True(t, errors.Is(err, mongo.ErrNoDocuments))

	var sd models.SelfDeclaredData
	require.NoError(t, worker.mongo.Collection(config.AppConfig.SelfDeclaredCollection).
		FindOne(context.Background(), bson.M{"cpf": cpf}).Decode(&sd))
	require.NotNil(t, sd.Nacionalidade)
	assert.Equal(t, "Brasil", *sd.Nacionalidade)
}

func TestHandleSalesforceSyncJob_AnonimizacaoWipesMirrorWithoutDados(t *testing.T) {
	worker, _, cleanup := setupSyncWorkerTest(t)
	defer cleanup()

	if config.AppConfig.SelfDeclaredCollection == "" {
		config.AppConfig.SelfDeclaredCollection = "self_declared"
	}
	if config.AppConfig.UserConfigCollection == "" {
		config.AppConfig.UserConfigCollection = "user_config"
	}

	cpf := "14202478754"
	oldEmail := "old@test.com"
	nome := "Maria"
	phone := "5521988888888"
	accountID := "001XX000004TMIQ"
	_, err := worker.mongo.Collection(config.AppConfig.SelfDeclaredCollection).InsertOne(context.Background(), models.SelfDeclaredData{
		CPF:          cpf,
		NomeExibicao: &nome,
		Email: &models.Email{
			Principal: &models.EmailPrincipal{Valor: &oldEmail},
		},
		Telefone: &models.Telefone{
			Principal: &models.TelefonePrincipal{Valor: &phone},
		},
		SalesforceAccountID: &accountID,
	})
	require.NoError(t, err)

	_, err = worker.mongo.Collection(config.AppConfig.UserConfigCollection).InsertOne(context.Background(), models.UserConfig{
		CPF: cpf,
		SalesforceConsentimentos: map[string]models.SalesforceConsentimentoEntry{
			"PREF_Lembrete_Pagamento": {Categoria: "PREF_Lembrete_Pagamento", Status: "IN", OptIn: true},
		},
	})
	require.NoError(t, err)

	job := &SyncJob{
		ID:         "job-sf-anon-wipe",
		Type:       SalesforceSyncQueue,
		Key:        cpf,
		Collection: SalesforceSyncQueue,
		Origin:     SyncOriginSalesforce,
		Data: SalesforceSyncPayload{
			CPF:       cpf,
			Evento:    SalesforceWebhookEventAnonimizacao,
			UpdatedAt: "2026-08-27T17:00:00Z",
		},
	}
	require.NoError(t, worker.handleSalesforceSyncJob(context.Background(), job))

	var sd models.SelfDeclaredData
	require.NoError(t, worker.mongo.Collection(config.AppConfig.SelfDeclaredCollection).
		FindOne(context.Background(), bson.M{"cpf": cpf}).Decode(&sd))
	assert.Nil(t, sd.Email)
	assert.Nil(t, sd.Telefone)
	assert.Nil(t, sd.NomeExibicao)
	assert.Nil(t, sd.SalesforceAccountID)
	assert.True(t, sd.SalesforceAnonymized)
	require.NotNil(t, sd.SalesforceAnonymizedAt)
	require.NotNil(t, sd.SalesforceUpdatedAt)
	assert.Equal(t, "2026-08-27T17:00:00Z", sd.SalesforceUpdatedAt.UTC().Format(time.RFC3339))

	var uc models.UserConfig
	require.NoError(t, worker.mongo.Collection(config.AppConfig.UserConfigCollection).
		FindOne(context.Background(), bson.M{"cpf": cpf}).Decode(&uc))
	assert.Empty(t, uc.SalesforceConsentimentos)
}

func TestHandleSalesforceSyncJob_AnonimizacaoUpsertsWhenSelfDeclaredMissing(t *testing.T) {
	worker, _, cleanup := setupSyncWorkerTest(t)
	defer cleanup()

	if config.AppConfig.SelfDeclaredCollection == "" {
		config.AppConfig.SelfDeclaredCollection = "self_declared"
	}
	if config.AppConfig.UserConfigCollection == "" {
		config.AppConfig.UserConfigCollection = "user_config"
	}

	cpf := "14202478754"
	err := worker.mongo.Collection(config.AppConfig.SelfDeclaredCollection).
		FindOne(context.Background(), bson.M{"cpf": cpf}).Err()
	require.ErrorIs(t, err, mongo.ErrNoDocuments)

	job := &SyncJob{
		ID:         "job-sf-anon-upsert",
		Type:       SalesforceSyncQueue,
		Key:        cpf,
		Collection: SalesforceSyncQueue,
		Origin:     SyncOriginSalesforce,
		Data: SalesforceSyncPayload{
			CPF:       cpf,
			Evento:    SalesforceWebhookEventAnonimizacao,
			UpdatedAt: "2026-08-27T17:00:00Z",
		},
	}
	require.NoError(t, worker.handleSalesforceSyncJob(context.Background(), job))

	var raw bson.M
	require.NoError(t, worker.mongo.Collection(config.AppConfig.SelfDeclaredCollection).
		FindOne(context.Background(), bson.M{"cpf": cpf}).Decode(&raw))

	assert.Equal(t, cpf, raw["cpf"])
	assert.Equal(t, true, raw["salesforce_anonymized"])
	require.NotNil(t, raw["salesforce_anonymized_at"])
	require.NotNil(t, raw["salesforce_updated_at"])
	require.NotNil(t, raw["salesforce_synced_at"])
	require.NotNil(t, raw["updated_at"])

	piiFields := []string{
		"email", "telefone", "telefone_pending", "endereco", "nome_exibicao",
		"raca", "genero", "renda_familiar", "escolaridade", "deficiencia",
		"nascimento", "nacionalidade", "idioma", "passaporte", "is_tourist",
		"complemento", "tipo_telefone1", "tipo_telefone2", "tipo_telefone3",
		"telefone_internacional", "canal_origem", "canal_ultima_modificacao",
		"salesforce_account_id",
	}
	for _, field := range piiFields {
		_, present := raw[field]
		assert.False(t, present, "upserted self_declared must not retain PII field %q", field)
	}

	var sd models.SelfDeclaredData
	require.NoError(t, worker.mongo.Collection(config.AppConfig.SelfDeclaredCollection).
		FindOne(context.Background(), bson.M{"cpf": cpf}).Decode(&sd))
	assert.True(t, sd.SalesforceAnonymized)
	assert.Nil(t, sd.Email)
	assert.Nil(t, sd.Telefone)
	assert.Nil(t, sd.NomeExibicao)
	assert.Nil(t, sd.Endereco)
	assert.Nil(t, sd.SalesforceAccountID)
	require.NotNil(t, sd.SalesforceUpdatedAt)
	assert.Equal(t, "2026-08-27T17:00:00Z", sd.SalesforceUpdatedAt.UTC().Format(time.RFC3339))
}

func TestHandleSalesforceSyncJob_AnonimizacaoRespectsStaleUpdatedAt(t *testing.T) {
	worker, _, cleanup := setupSyncWorkerTest(t)
	defer cleanup()

	if config.AppConfig.SelfDeclaredCollection == "" {
		config.AppConfig.SelfDeclaredCollection = "self_declared"
	}

	cpf := "14202478754"
	newer := time.Date(2026, 8, 27, 18, 0, 0, 0, time.UTC)
	email := "keep@test.com"
	_, err := worker.mongo.Collection(config.AppConfig.SelfDeclaredCollection).InsertOne(context.Background(), models.SelfDeclaredData{
		CPF:                 cpf,
		Email:               &models.Email{Principal: &models.EmailPrincipal{Valor: &email}},
		SalesforceUpdatedAt: &newer,
	})
	require.NoError(t, err)

	job := &SyncJob{
		ID:         "job-sf-anon-stale",
		Type:       SalesforceSyncQueue,
		Key:        cpf,
		Collection: SalesforceSyncQueue,
		Origin:     SyncOriginSalesforce,
		Data: SalesforceSyncPayload{
			CPF:       cpf,
			Evento:    SalesforceWebhookEventAnonimizacao,
			UpdatedAt: "2026-08-27T17:00:00Z",
		},
	}
	require.NoError(t, worker.handleSalesforceSyncJob(context.Background(), job))

	var sd models.SelfDeclaredData
	require.NoError(t, worker.mongo.Collection(config.AppConfig.SelfDeclaredCollection).
		FindOne(context.Background(), bson.M{"cpf": cpf}).Decode(&sd))
	require.NotNil(t, sd.Email)
	require.NotNil(t, sd.Email.Principal)
	require.NotNil(t, sd.Email.Principal.Valor)
	assert.Equal(t, "keep@test.com", *sd.Email.Principal.Valor)
	assert.False(t, sd.SalesforceAnonymized)
}

func TestHandleSalesforceSyncJob_DeltaNullClearsEmail(t *testing.T) {
	worker, _, cleanup := setupSyncWorkerTest(t)
	defer cleanup()

	if config.AppConfig.SelfDeclaredCollection == "" {
		config.AppConfig.SelfDeclaredCollection = "self_declared"
	}
	if config.AppConfig.UserConfigCollection == "" {
		config.AppConfig.UserConfigCollection = "user_config"
	}

	cpf := "14202478754"
	oldEmail := "old@test.com"
	_, err := worker.mongo.Collection(config.AppConfig.SelfDeclaredCollection).InsertOne(context.Background(), models.SelfDeclaredData{
		CPF: cpf,
		Email: &models.Email{
			Principal: &models.EmailPrincipal{Valor: &oldEmail},
		},
	})
	require.NoError(t, err)

	job := &SyncJob{
		ID:         "job-sf-null-email",
		Type:       SalesforceSyncQueue,
		Key:        cpf,
		Collection: SalesforceSyncQueue,
		Origin:     SyncOriginSalesforce,
		Data: SalesforceSyncPayload{
			CPF:    cpf,
			Evento: SalesforceWebhookEventAtualizacao,
			Dados:  json.RawMessage(`{"email":null}`),
		},
	}
	require.NoError(t, worker.handleSalesforceSyncJob(context.Background(), job))

	var sd models.SelfDeclaredData
	require.NoError(t, worker.mongo.Collection(config.AppConfig.SelfDeclaredCollection).
		FindOne(context.Background(), bson.M{"cpf": cpf}).Decode(&sd))
	assert.Nil(t, sd.Email)
	assert.False(t, sd.SalesforceAnonymized)
}

func TestHandleSalesforceSyncJob_DeltaEmptyStringKeepsEmailField(t *testing.T) {
	worker, _, cleanup := setupSyncWorkerTest(t)
	defer cleanup()

	if config.AppConfig.SelfDeclaredCollection == "" {
		config.AppConfig.SelfDeclaredCollection = "self_declared"
	}

	cpf := "14202478754"
	oldEmail := "old@test.com"
	_, err := worker.mongo.Collection(config.AppConfig.SelfDeclaredCollection).InsertOne(context.Background(), models.SelfDeclaredData{
		CPF: cpf,
		Email: &models.Email{
			Principal: &models.EmailPrincipal{Valor: &oldEmail},
		},
	})
	require.NoError(t, err)

	job := &SyncJob{
		ID:         "job-sf-empty-email",
		Type:       SalesforceSyncQueue,
		Key:        cpf,
		Collection: SalesforceSyncQueue,
		Origin:     SyncOriginSalesforce,
		Data: SalesforceSyncPayload{
			CPF:    cpf,
			Evento: SalesforceWebhookEventAtualizacao,
			Dados:  json.RawMessage(`{"email":""}`),
		},
	}
	require.NoError(t, worker.handleSalesforceSyncJob(context.Background(), job))

	var sd models.SelfDeclaredData
	require.NoError(t, worker.mongo.Collection(config.AppConfig.SelfDeclaredCollection).
		FindOne(context.Background(), bson.M{"cpf": cpf}).Decode(&sd))
	require.NotNil(t, sd.Email)
	require.NotNil(t, sd.Email.Principal)
	require.NotNil(t, sd.Email.Principal.Valor)
	assert.Equal(t, "", *sd.Email.Principal.Valor)
}

func TestHandleSalesforceSyncJob_SkipsStaleUpdatedAt(t *testing.T) {
	worker, _, cleanup := setupSyncWorkerTest(t)
	defer cleanup()

	if config.AppConfig.SelfDeclaredCollection == "" {
		config.AppConfig.SelfDeclaredCollection = "self_declared"
	}

	cpf := "14202478754"
	newer := time.Date(2026, 8, 27, 18, 0, 0, 0, time.UTC)
	genero := "Homem cisgênero"
	_, err := worker.mongo.Collection(config.AppConfig.SelfDeclaredCollection).InsertOne(context.Background(), models.SelfDeclaredData{
		CPF:                 cpf,
		SalesforceUpdatedAt: &newer,
		Genero:              &genero,
	})
	require.NoError(t, err)

	job := &SyncJob{
		ID:         "job-sf-stale",
		Type:       SalesforceSyncQueue,
		Key:        cpf,
		Collection: SalesforceSyncQueue,
		Origin:     SyncOriginSalesforce,
		Data: SalesforceSyncPayload{
			CPF:       cpf,
			Evento:    SalesforceWebhookEventAtualizacao,
			UpdatedAt: "2026-08-27T17:00:00Z",
			Dados:     json.RawMessage(`{"genero":"Mulher_cisgenero"}`),
		},
	}
	require.NoError(t, worker.handleSalesforceSyncJob(context.Background(), job))

	var sd models.SelfDeclaredData
	require.NoError(t, worker.mongo.Collection(config.AppConfig.SelfDeclaredCollection).
		FindOne(context.Background(), bson.M{"cpf": cpf}).Decode(&sd))
	require.NotNil(t, sd.Genero)
	assert.Equal(t, "Homem cisgênero", *sd.Genero)
}

func TestHandleSalesforceSyncJob_AppliesConsentimentoToUserConfig(t *testing.T) {
	worker, _, cleanup := setupSyncWorkerTest(t)
	defer cleanup()

	if config.AppConfig.SelfDeclaredCollection == "" {
		config.AppConfig.SelfDeclaredCollection = "self_declared"
	}
	if config.AppConfig.UserConfigCollection == "" {
		config.AppConfig.UserConfigCollection = "user_config"
	}

	cpf := "14202478754"
	dados := json.RawMessage(`{"consentimento":[{"categoria":"Comunicacao","status":"OUT","motivo":"nao desejo"}]}`)

	job := &SyncJob{
		ID:         "job-sf-consent",
		Type:       SalesforceSyncQueue,
		Key:        cpf,
		Collection: SalesforceSyncQueue,
		Origin:     SyncOriginSalesforce,
		Data: SalesforceSyncPayload{
			CPF:    cpf,
			Evento: SalesforceWebhookEventAtualizacao,
			Dados:  dados,
		},
	}
	require.NoError(t, worker.handleSalesforceSyncJob(context.Background(), job))

	var uc models.UserConfig
	require.NoError(t, worker.mongo.Collection(config.AppConfig.UserConfigCollection).
		FindOne(context.Background(), bson.M{"cpf": cpf}).Decode(&uc))
	require.NotNil(t, uc.SalesforceConsentimentos)
	entry := uc.SalesforceConsentimentos["Comunicacao"]
	assert.Equal(t, "Comunicacao", entry.Categoria)
	assert.Equal(t, "OUT", entry.Status)
	assert.False(t, entry.OptIn)
	assert.Empty(t, uc.CategoryOptIns)
	assert.False(t, uc.OptIn)
}

func TestMaybeEnqueueSalesforcePush_SkipsWhenOriginSalesforce(t *testing.T) {
	worker, _, cleanup := setupSyncWorkerTest(t)
	defer cleanup()

	config.AppConfig.SalesforceBaseURL = "https://sf.example.com"
	defer func() { config.AppConfig.SalesforceBaseURL = "" }()

	worker.maybeEnqueueSalesforcePush(&SyncJob{
		Type:        "self_declared_email",
		Key:         "14202478754",
		Origin:      SyncOriginSalesforce,
		BearerToken: "jwt",
	})

	n, err := worker.redis.LLen(context.Background(), syncQueueKey(SalesforcePushQueue)).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(0), n)
}

func TestMaybeEnqueueSalesforcePush_Enqueues(t *testing.T) {
	worker, _, cleanup := setupSyncWorkerTest(t)
	defer cleanup()

	config.AppConfig.SalesforceBaseURL = "https://sf.example.com"
	defer func() { config.AppConfig.SalesforceBaseURL = "" }()

	worker.maybeEnqueueSalesforcePush(&SyncJob{
		ID:          "j1",
		Type:        "self_declared_email",
		Key:         "14202478754",
		BearerToken: "user-jwt",
	})

	n, err := worker.redis.LLen(context.Background(), syncQueueKey(SalesforcePushQueue)).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(1), n)

	raw, err := worker.claimReliableJob(context.Background(), SalesforcePushQueue)
	require.NoError(t, err)
	require.NotEmpty(t, raw)
	var job SyncJob
	require.NoError(t, json.Unmarshal([]byte(raw), &job))
	assert.Equal(t, SalesforcePushQueue, job.Type)
	assert.Equal(t, "14202478754", job.Key)
	assert.True(t, strings.HasPrefix(job.BearerToken, bearerSealPrefix))
	assert.NotContains(t, raw, "user-jwt")
	opened, err := bearerFromQueue(job.BearerToken, job.Type, job.Key)
	require.NoError(t, err)
	assert.Equal(t, "user-jwt", opened)
	payloadBytes, err := json.Marshal(job.Data)
	require.NoError(t, err)
	var payload SalesforcePushPayload
	require.NoError(t, json.Unmarshal(payloadBytes, &payload))
	assert.Equal(t, "14202478754", payload.CPF)
	assert.Empty(t, payload.BearerToken)
	assert.NotContains(t, string(payloadBytes), "user-jwt")
	require.NoError(t, worker.ackReliableJob(context.Background(), SalesforcePushQueue, raw))
}

func TestHandleSalesforcePushJob_OpensSealedBearer(t *testing.T) {
	worker, _, cleanup := setupSyncWorkerTest(t)
	defer cleanup()

	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"cpf":"14202478754","accountId":"001abc"}`))
	}))
	defer srv.Close()
	worker.SetSalesforceClient(clients.NewSalesforceClient(srv.URL, time.Second, clients.StaticBearerToken("ignored")))

	sealed, _, err := prepareBearerForQueue("real-user-jwt", SalesforcePushQueue, "14202478754")
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(sealed, bearerSealPrefix))

	err = worker.handleSalesforcePushJob(context.Background(), &SyncJob{
		Type:        SalesforcePushQueue,
		Key:         "14202478754",
		BearerToken: sealed,
		Data:        SalesforcePushPayload{CPF: "14202478754"},
	})
	require.NoError(t, err)
	assert.Equal(t, "Bearer real-user-jwt", gotAuth)
}

func TestHandleSalesforcePushJob_RequiresBearer(t *testing.T) {
	worker, _, cleanup := setupSyncWorkerTest(t)
	defer cleanup()
	worker.SetSalesforceClient(nil)

	err := worker.handleSalesforcePushJob(context.Background(), &SyncJob{
		Type: SalesforcePushQueue,
		Key:  "14202478754",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "bearer token")
}

func testJWTWithExp(exp int64) string {
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none"}`))
	payload := base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf(`{"exp":%d}`, exp)))
	return header + "." + payload + ".sig"
}

func TestSalesforceBearerExpired(t *testing.T) {
	assert.False(t, salesforceBearerExpired("jwt"))
	assert.False(t, salesforceBearerExpired("a.b"))
	assert.False(t, salesforceBearerExpired(testJWTWithExp(time.Now().Add(time.Hour).Unix())))
	assert.True(t, salesforceBearerExpired(testJWTWithExp(1)))
}

func TestHandleSalesforcePushJob_ExpiredBearerIsNonRetryable(t *testing.T) {
	worker, _, cleanup := setupSyncWorkerTest(t)
	defer cleanup()
	worker.SetSalesforceClient(clients.NewSalesforceClient("https://sf.example.com", time.Second, clients.StaticBearerToken("jwt")))

	err := worker.handleSalesforcePushJob(context.Background(), &SyncJob{
		Type:        SalesforcePushQueue,
		Key:         "14202478754",
		BearerToken: testJWTWithExp(1),
		Data:        SalesforcePushPayload{CPF: "14202478754"},
	})
	require.Error(t, err)
	assert.True(t, isNonRetryableSyncError(err))
	assert.Contains(t, err.Error(), "expired")
}

func TestHandleSalesforcePushJob_UnauthorizedIsNonRetryable(t *testing.T) {
	worker, _, cleanup := setupSyncWorkerTest(t)
	defer cleanup()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"errors":[{"code":"UNAUTHORIZED","message":"invalid token"}]}`))
	}))
	defer srv.Close()
	worker.SetSalesforceClient(clients.NewSalesforceClient(srv.URL, time.Second, clients.StaticBearerToken("jwt")))

	err := worker.handleSalesforcePushJob(context.Background(), &SyncJob{
		Type:        SalesforcePushQueue,
		Key:         "14202478754",
		BearerToken: "jwt",
		Data:        SalesforcePushPayload{CPF: "14202478754"},
	})
	require.Error(t, err)
	assert.True(t, isNonRetryableSyncError(err))
}

func TestHandleSyncFailure_NonRetryableGoesToDLQ(t *testing.T) {
	worker, _, cleanup := setupSyncWorkerTest(t)
	defer cleanup()

	job := &SyncJob{
		ID:          "job-nr",
		Type:        SalesforcePushQueue,
		Key:         "14202478754",
		BearerToken: "user-jwt",
		Data:        SalesforcePushPayload{CPF: "14202478754", BearerToken: "legacy-jwt"},
		RetryCount:  0,
		MaxRetries:  5,
	}
	worker.handleSyncFailure(job, newNonRetryableSyncError(fmt.Errorf("salesforce patch failed: unauthorized")))

	n, err := worker.redis.LLen(context.Background(), syncQueueKey(SalesforcePushQueue)).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(0), n)

	raw, err := worker.redis.LRange(context.Background(), syncDLQKey(SalesforcePushQueue), 0, 0).Result()
	require.NoError(t, err)
	require.Len(t, raw, 1)
	assert.NotContains(t, raw[0], "user-jwt")
	assert.NotContains(t, raw[0], "legacy-jwt")
	var dlq DLQJob
	require.NoError(t, json.Unmarshal([]byte(raw[0]), &dlq))
	assert.Empty(t, dlq.OriginalJob.BearerToken)
}

// Synthetic citizen data that a failing Salesforce response echoes in its body (DEV-1030).
var syntheticSalesforceCitizenValues = []string{
	"Fulana Sintetica de Tal",
	"fulana.sintetica@example.invalid",
	"5521900000000",
	"1990-01-02",
	"Rua Sintetica 123",
}

const syntheticSalesforceCitizenResponse = `{"nome":"Fulana Sintetica de Tal","email":"fulana.sintetica@example.invalid",` +
	`"telefone1":"5521900000000","dataNascimento":"1990-01-02","endereco":{"logradouro":"Rua Sintetica 123"}}`

func assertNoSalesforceCitizenData(t *testing.T, where, text string) {
	t.Helper()
	for _, value := range syntheticSalesforceCitizenValues {
		assert.NotContains(t, text, value, "%s carries the Salesforce response body", where)
	}
}

// runSalesforcePushAgainst500 runs one salesforce_push job through processJob against an upstream whose
// 500 response echoes citizen data, and returns the captured logs and the worker (to read the queues).
func runSalesforcePushAgainst500(t *testing.T, patchStatus, retryCount int) (*SyncWorker, *observer.ObservedLogs) {
	t.Helper()
	worker, _, cleanup := setupSyncWorkerTest(t)
	t.Cleanup(cleanup)
	logger, logs := observedLogger(zapcore.DebugLevel)
	worker.logger = logger

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Correlation-Id", "corr-4f2c")
		if r.Method == http.MethodPatch && patchStatus != http.StatusInternalServerError {
			w.WriteHeader(patchStatus)
			_, _ = w.Write([]byte(`{"errors":[{"code":"NAO_ENCONTRADO","message":"not found"}]}`))
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(syntheticSalesforceCitizenResponse))
	}))
	t.Cleanup(srv.Close)
	worker.SetSalesforceClient(clients.NewSalesforceClient(srv.URL, time.Second, clients.StaticBearerToken("ignored")))

	worker.processJob(&SyncJob{
		ID:          "job-sf-500",
		Type:        SalesforcePushQueue,
		Key:         "14202478754",
		BearerToken: "user-jwt",
		Data:        SalesforcePushPayload{CPF: "14202478754"},
		RetryCount:  retryCount,
		MaxRetries:  5,
	})
	return worker, logs
}

// assertSalesforceFailureLogsAreClean checks every captured entry (message and fields) and returns the
// "error" field of the entries logged under msg.
func assertSalesforceFailureLogsAreClean(t *testing.T, logs *observer.ObservedLogs, msg string) string {
	t.Helper()
	for _, entry := range logs.All() {
		assertNoSalesforceCitizenData(t, "log message "+entry.Message, entry.Message)
		for key, value := range entry.ContextMap() {
			assertNoSalesforceCitizenData(t, fmt.Sprintf("field %q of log %q", key, entry.Message), fmt.Sprint(value))
		}
	}
	entries := logs.FilterMessage(msg).All()
	require.Len(t, entries, 1, "expected exactly one %q log", msg)
	return fmt.Sprint(entries[0].ContextMap()["error"])
}

func TestProcessJob_SalesforcePushServerError_KeepsResponseBodyOutOfLogsAndDLQ(t *testing.T) {
	cases := []struct {
		name        string
		patchStatus int
	}{
		{"patch 500", http.StatusInternalServerError},
		{"create 500 after patch 404", http.StatusNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// RetryCount at the limit: the failed attempt moves the job to the DLQ.
			worker, logs := runSalesforcePushAgainst500(t, tc.patchStatus, 4)

			completed := assertSalesforceFailureLogsAreClean(t, logs, "sync job completed")
			assert.Contains(t, completed, "status 500")
			assert.Contains(t, completed, "corr-4f2c")
			moved := assertSalesforceFailureLogsAreClean(t, logs, "job moved to DLQ")
			assert.Contains(t, moved, "status 500")

			raw, err := worker.redis.LRange(context.Background(), syncDLQKey(SalesforcePushQueue), 0, -1).Result()
			require.NoError(t, err)
			require.Len(t, raw, 1)
			assertNoSalesforceCitizenData(t, "DLQ job", raw[0])
			var dlq DLQJob
			require.NoError(t, json.Unmarshal([]byte(raw[0]), &dlq))
			assert.Contains(t, dlq.Error, "status 500")
			assert.Contains(t, dlq.Error, "corr-4f2c")
			assertNoSalesforceCitizenData(t, "DLQ error", dlq.Error)
		})
	}
}

func TestProcessJob_SalesforcePushServerError_RequeueKeepsResponseBodyOutOfLogsAndQueue(t *testing.T) {
	worker, logs := runSalesforcePushAgainst500(t, http.StatusInternalServerError, 0)

	completed := assertSalesforceFailureLogsAreClean(t, logs, "sync job completed")
	assert.Contains(t, completed, "status 500")
	assert.Len(t, logs.FilterMessage("job re-queued for retry").All(), 1)

	queued, err := worker.redis.LRange(context.Background(), syncQueueKey(SalesforcePushQueue), 0, -1).Result()
	require.NoError(t, err)
	require.Len(t, queued, 1, "the retry policy is unchanged: the job goes back to the queue")
	assertNoSalesforceCitizenData(t, "requeued job", queued[0])

	dlq, err := worker.redis.LLen(context.Background(), syncDLQKey(SalesforcePushQueue)).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(0), dlq)
}

// syntheticSalesforceTransportCPF is the CPF in the request path of the salesforce_push jobs that
// fail at the transport level (DEV-1035); it must not reach a log or the DLQ error.
const syntheticSalesforceTransportCPF = "14202478754"

// runSalesforcePushAgainstClosedServer runs one salesforce_push job through processJob against a
// Salesforce that refuses the connection, and returns the worker (to read the queues) and the logs.
func runSalesforcePushAgainstClosedServer(t *testing.T, retryCount int) (*SyncWorker, *observer.ObservedLogs) {
	t.Helper()
	worker, _, cleanup := setupSyncWorkerTest(t)
	t.Cleanup(cleanup)
	logger, logs := observedLogger(zapcore.DebugLevel)
	worker.logger = logger

	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	closedURL := srv.URL
	srv.Close()
	worker.SetSalesforceClient(clients.NewSalesforceClient(closedURL, time.Second, clients.StaticBearerToken("ignored")))

	worker.processJob(&SyncJob{
		ID:          "job-sf-transport",
		Type:        SalesforcePushQueue,
		Key:         syntheticSalesforceTransportCPF,
		BearerToken: "user-jwt",
		Data:        SalesforcePushPayload{CPF: syntheticSalesforceTransportCPF},
		RetryCount:  retryCount,
		MaxRetries:  5,
	})
	return worker, logs
}

// salesforceTransportFailureLog returns the "error" field of the single entry logged under msg and
// fails when that entry (message or any field) carries the CPF or the request path.
func salesforceTransportFailureLog(t *testing.T, logs *observer.ObservedLogs, msg string) string {
	t.Helper()
	entries := logs.FilterMessage(msg).All()
	require.Len(t, entries, 1, "expected exactly one %q log", msg)
	entry := entries[0]
	for key, value := range entry.ContextMap() {
		text := fmt.Sprint(value)
		assert.NotContains(t, text, syntheticSalesforceTransportCPF, "field %q of log %q carries the CPF", key, msg)
		assert.NotContains(t, text, "/api/private", "field %q of log %q carries the request URL", key, msg)
	}
	return fmt.Sprint(entry.ContextMap()["error"])
}

func TestProcessJob_SalesforcePushTransportError_KeepsCPFOutOfLogsAndDLQ(t *testing.T) {
	// RetryCount at the limit: the failed attempt moves the job to the DLQ.
	worker, logs := runSalesforcePushAgainstClosedServer(t, 4)

	completed := salesforceTransportFailureLog(t, logs, "sync job completed")
	assert.Contains(t, completed, "salesforce patch failed: failed to execute salesforce request: PATCH:")
	assert.Contains(t, completed, "connection refused")
	moved := salesforceTransportFailureLog(t, logs, "job moved to DLQ")
	assert.Contains(t, moved, "connection refused")

	raw, err := worker.redis.LRange(context.Background(), syncDLQKey(SalesforcePushQueue), 0, -1).Result()
	require.NoError(t, err)
	require.Len(t, raw, 1)
	var dlq DLQJob
	require.NoError(t, json.Unmarshal([]byte(raw[0]), &dlq))
	assert.Contains(t, dlq.Error, "failed to execute salesforce request: PATCH:")
	assert.Contains(t, dlq.Error, "connection refused")
	assert.NotContains(t, dlq.Error, syntheticSalesforceTransportCPF)
	assert.NotContains(t, dlq.Error, "/api/private")
}

func TestProcessJob_SalesforcePushTransportError_RetryPolicyIsUnchanged(t *testing.T) {
	worker, logs := runSalesforcePushAgainstClosedServer(t, 0)

	completed := salesforceTransportFailureLog(t, logs, "sync job completed")
	assert.Contains(t, completed, "connection refused")
	assert.Len(t, logs.FilterMessage("job re-queued for retry").All(), 1)
	assert.Empty(t, logs.FilterMessage("job moved to DLQ").All())

	queued, err := worker.redis.LRange(context.Background(), syncQueueKey(SalesforcePushQueue), 0, -1).Result()
	require.NoError(t, err)
	require.Len(t, queued, 1, "a transport failure is retried: the job goes back to the queue")

	dlq, err := worker.redis.LLen(context.Background(), syncDLQKey(SalesforcePushQueue)).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(0), dlq)
}

func TestMaybeEnqueueSalesforcePush_SkipsWithoutBearer(t *testing.T) {
	worker, _, cleanup := setupSyncWorkerTest(t)
	defer cleanup()

	config.AppConfig.SalesforceBaseURL = "https://sf.example.com"
	defer func() { config.AppConfig.SalesforceBaseURL = "" }()

	worker.maybeEnqueueSalesforcePush(&SyncJob{
		Type: "self_declared_email",
		Key:  "14202478754",
	})

	n, err := worker.redis.LLen(context.Background(), syncQueueKey(SalesforcePushQueue)).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(0), n)
}

func TestHandleSalesforceSyncJob_ConsentimentoMergePreservesExistingCategories(t *testing.T) {
	worker, _, cleanup := setupSyncWorkerTest(t)
	defer cleanup()

	if config.AppConfig.UserConfigCollection == "" {
		config.AppConfig.UserConfigCollection = "user_config"
	}

	cpf := "11144477735"
	_, err := worker.mongo.Collection(config.AppConfig.UserConfigCollection).InsertOne(context.Background(), models.UserConfig{
		CPF:   cpf,
		OptIn: true,
		CategoryOptIns: map[string]bool{
			"Comunicacao": true,
			"Marketing":   true,
		},
		SalesforceConsentimentos: map[string]models.SalesforceConsentimentoEntry{
			"Comunicacao": {Categoria: "Comunicacao", Status: "IN", OptIn: true},
			"Marketing":   {Categoria: "Marketing", Status: "IN", OptIn: true},
		},
	})
	require.NoError(t, err)

	job := &SyncJob{
		ID:         "job-sf-consent-merge",
		Type:       SalesforceSyncQueue,
		Key:        cpf,
		Collection: SalesforceSyncQueue,
		Origin:     SyncOriginSalesforce,
		Data: SalesforceSyncPayload{
			CPF:    cpf,
			Evento: SalesforceWebhookEventAtualizacao,
			Dados:  json.RawMessage(`{"consentimento":[{"categoria":"Comunicacao","status":"OUT","motivo":"nao desejo"}]}`),
		},
	}
	require.NoError(t, worker.handleSalesforceSyncJob(context.Background(), job))

	var uc models.UserConfig
	require.NoError(t, worker.mongo.Collection(config.AppConfig.UserConfigCollection).
		FindOne(context.Background(), bson.M{"cpf": cpf}).Decode(&uc))
	assert.True(t, uc.OptIn)
	require.NotNil(t, uc.CategoryOptIns)
	assert.True(t, uc.CategoryOptIns["Comunicacao"])
	assert.True(t, uc.CategoryOptIns["Marketing"])
	require.NotNil(t, uc.SalesforceConsentimentos)
	assert.False(t, uc.SalesforceConsentimentos["Comunicacao"].OptIn)
	assert.Equal(t, "OUT", uc.SalesforceConsentimentos["Comunicacao"].Status)
	assert.True(t, uc.SalesforceConsentimentos["Marketing"].OptIn)
}

func TestHandleSalesforceSyncJob_ConsentimentoSameCategoriaDifferentCanal(t *testing.T) {
	worker, _, cleanup := setupSyncWorkerTest(t)
	defer cleanup()

	if config.AppConfig.UserConfigCollection == "" {
		config.AppConfig.UserConfigCollection = "user_config"
	}

	cpf := "11144477735"
	_, err := worker.mongo.Collection(config.AppConfig.UserConfigCollection).InsertOne(context.Background(), models.UserConfig{
		CPF:   cpf,
		OptIn: true,
		CategoryOptIns: map[string]bool{
			"PREF_X|Portal Pref.Rio": true,
		},
		SalesforceConsentimentos: map[string]models.SalesforceConsentimentoEntry{
			"PREF_X|Portal Pref.Rio": {
				Categoria: "PREF_X",
				Canal:     "Portal Pref.Rio",
				Status:    "IN",
				OptIn:     true,
			},
		},
	})
	require.NoError(t, err)

	job := &SyncJob{
		ID:         "job-sf-consent-canal",
		Type:       SalesforceSyncQueue,
		Key:        cpf,
		Collection: SalesforceSyncQueue,
		Origin:     SyncOriginSalesforce,
		Data: SalesforceSyncPayload{
			CPF:    cpf,
			Evento: SalesforceWebhookEventAtualizacao,
			Dados:  json.RawMessage(`{"consentimento":[{"categoria":"PREF_X","status":"IN","canal":"WhatsApp","finalidade":"lembrete","data":"2026-08-27T10:00:00Z"}]}`),
		},
	}
	require.NoError(t, worker.handleSalesforceSyncJob(context.Background(), job))

	var uc models.UserConfig
	require.NoError(t, worker.mongo.Collection(config.AppConfig.UserConfigCollection).
		FindOne(context.Background(), bson.M{"cpf": cpf}).Decode(&uc))
	assert.True(t, uc.OptIn)
	require.NotNil(t, uc.CategoryOptIns)
	assert.True(t, uc.CategoryOptIns["PREF_X|Portal Pref.Rio"])
	_, hasRMIWhatsApp := uc.CategoryOptIns["PREF_X|WhatsApp"]
	assert.False(t, hasRMIWhatsApp)
	require.NotNil(t, uc.SalesforceConsentimentos)
	entry := uc.SalesforceConsentimentos["PREF_X|WhatsApp"]
	assert.Equal(t, "PREF_X", entry.Categoria)
	assert.Equal(t, "WhatsApp", entry.Canal)
	assert.Equal(t, "lembrete", entry.Finalidade)
	assert.Equal(t, "2026-08-27T10:00:00Z", entry.Data)
	assert.True(t, entry.OptIn)
	portal := uc.SalesforceConsentimentos["PREF_X|Portal Pref.Rio"]
	assert.True(t, portal.OptIn)
}

func TestHandleSalesforceSyncJob_ConsentimentoNullClearsAll(t *testing.T) {
	worker, _, cleanup := setupSyncWorkerTest(t)
	defer cleanup()

	if config.AppConfig.UserConfigCollection == "" {
		config.AppConfig.UserConfigCollection = "user_config"
	}

	cpf := "11144477735"
	_, err := worker.mongo.Collection(config.AppConfig.UserConfigCollection).InsertOne(context.Background(), models.UserConfig{
		CPF:   cpf,
		OptIn: true,
		CategoryOptIns: map[string]bool{
			"Comunicacao": true,
			"Marketing":   true,
		},
		SalesforceConsentimentos: map[string]models.SalesforceConsentimentoEntry{
			"Comunicacao": {Categoria: "Comunicacao", OptIn: true},
		},
	})
	require.NoError(t, err)

	job := &SyncJob{
		ID:         "job-sf-consent-null",
		Type:       SalesforceSyncQueue,
		Key:        cpf,
		Collection: SalesforceSyncQueue,
		Origin:     SyncOriginSalesforce,
		Data: SalesforceSyncPayload{
			CPF:    cpf,
			Evento: SalesforceWebhookEventAtualizacao,
			Dados:  json.RawMessage(`{"consentimento":null}`),
		},
	}
	require.NoError(t, worker.handleSalesforceSyncJob(context.Background(), job))

	var uc models.UserConfig
	require.NoError(t, worker.mongo.Collection(config.AppConfig.UserConfigCollection).
		FindOne(context.Background(), bson.M{"cpf": cpf}).Decode(&uc))
	assert.True(t, uc.OptIn)
	require.NotNil(t, uc.CategoryOptIns)
	assert.True(t, uc.CategoryOptIns["Comunicacao"])
	assert.True(t, uc.CategoryOptIns["Marketing"])
	assert.Empty(t, uc.SalesforceConsentimentos)
}

func TestHandleSalesforceSyncJob_InvalidConsentimentoJSON(t *testing.T) {
	worker, _, cleanup := setupSyncWorkerTest(t)
	defer cleanup()

	if config.AppConfig.SelfDeclaredCollection == "" {
		config.AppConfig.SelfDeclaredCollection = "self_declared"
	}
	if config.AppConfig.UserConfigCollection == "" {
		config.AppConfig.UserConfigCollection = "user_config"
	}

	cpf := "14202478754"
	job := &SyncJob{
		ID:         "job-sf-consent-bad",
		Type:       SalesforceSyncQueue,
		Key:        cpf,
		Collection: SalesforceSyncQueue,
		Origin:     SyncOriginSalesforce,
		Data: SalesforceSyncPayload{
			CPF:    cpf,
			Evento: SalesforceWebhookEventAtualizacao,
			Dados:  json.RawMessage(`{"consentimento":"not-an-array"}`),
		},
	}
	err := worker.handleSalesforceSyncJob(context.Background(), job)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "consentimento")
}

func TestHandleSalesforceSyncJob_RetriesAfterPartialConsentimentoFailure(t *testing.T) {
	worker, _, cleanup := setupSyncWorkerTest(t)
	defer cleanup()

	if config.AppConfig.SelfDeclaredCollection == "" {
		config.AppConfig.SelfDeclaredCollection = "self_declared"
	}
	if config.AppConfig.UserConfigCollection == "" {
		config.AppConfig.UserConfigCollection = "user_config"
	}

	cpf := "14202478754"
	updatedAt := "2026-08-27T17:00:00Z"
	first := &SyncJob{
		ID:         "job-sf-partial-1",
		Type:       SalesforceSyncQueue,
		Key:        cpf,
		Collection: SalesforceSyncQueue,
		Origin:     SyncOriginSalesforce,
		Data: SalesforceSyncPayload{
			CPF:       cpf,
			Evento:    SalesforceWebhookEventAtualizacao,
			UpdatedAt: updatedAt,
			Dados:     json.RawMessage(`{"email":"sf@test.com","consentimento":"not-an-array"}`),
		},
	}
	err := worker.handleSalesforceSyncJob(context.Background(), first)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "consentimento")

	var sd models.SelfDeclaredData
	require.NoError(t, worker.mongo.Collection(config.AppConfig.SelfDeclaredCollection).
		FindOne(context.Background(), bson.M{"cpf": cpf}).Decode(&sd))
	require.NotNil(t, sd.Email)
	require.NotNil(t, sd.Email.Principal)
	require.NotNil(t, sd.Email.Principal.Valor)
	assert.Equal(t, "sf@test.com", *sd.Email.Principal.Valor)
	assert.Nil(t, sd.SalesforceUpdatedAt)

	retry := &SyncJob{
		ID:         "job-sf-partial-2",
		Type:       SalesforceSyncQueue,
		Key:        cpf,
		Collection: SalesforceSyncQueue,
		Origin:     SyncOriginSalesforce,
		Data: SalesforceSyncPayload{
			CPF:       cpf,
			Evento:    SalesforceWebhookEventAtualizacao,
			UpdatedAt: updatedAt,
			Dados:     json.RawMessage(`{"email":"sf@test.com","consentimento":[{"categoria":"Comunicacao","status":"OUT","motivo":"nao desejo"}]}`),
		},
	}
	require.NoError(t, worker.handleSalesforceSyncJob(context.Background(), retry))

	require.NoError(t, worker.mongo.Collection(config.AppConfig.SelfDeclaredCollection).
		FindOne(context.Background(), bson.M{"cpf": cpf}).Decode(&sd))
	require.NotNil(t, sd.SalesforceUpdatedAt)
	assert.Equal(t, updatedAt, sd.SalesforceUpdatedAt.UTC().Format(time.RFC3339))

	var uc models.UserConfig
	require.NoError(t, worker.mongo.Collection(config.AppConfig.UserConfigCollection).
		FindOne(context.Background(), bson.M{"cpf": cpf}).Decode(&uc))
	require.NotNil(t, uc.SalesforceConsentimentos)
	assert.False(t, uc.SalesforceConsentimentos["Comunicacao"].OptIn)
	assert.Empty(t, uc.CategoryOptIns)
}

func TestHandleSalesforceSyncJob_InvalidUpdatedAt(t *testing.T) {
	worker, _, cleanup := setupSyncWorkerTest(t)
	defer cleanup()

	if config.AppConfig.SelfDeclaredCollection == "" {
		config.AppConfig.SelfDeclaredCollection = "self_declared"
	}

	cpf := "14202478754"
	job := &SyncJob{
		ID:         "job-sf-bad-updated-at",
		Type:       SalesforceSyncQueue,
		Key:        cpf,
		Collection: SalesforceSyncQueue,
		Origin:     SyncOriginSalesforce,
		Data: SalesforceSyncPayload{
			CPF:       cpf,
			Evento:    SalesforceWebhookEventAtualizacao,
			UpdatedAt: "not-a-date",
			Dados:     json.RawMessage(`{"genero":"Homem_cisgenero"}`),
		},
	}
	err := worker.handleSalesforceSyncJob(context.Background(), job)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "updatedAt")
}

func TestHandleSalesforceSyncJob_EmptyDadosObjectIsNoOp(t *testing.T) {
	worker, _, cleanup := setupSyncWorkerTest(t)
	defer cleanup()

	if config.AppConfig.SelfDeclaredCollection == "" {
		config.AppConfig.SelfDeclaredCollection = "self_declared"
	}

	cpf := "14202478754"
	job := &SyncJob{
		ID:         "job-sf-empty-dados",
		Type:       SalesforceSyncQueue,
		Key:        cpf,
		Collection: SalesforceSyncQueue,
		Origin:     SyncOriginSalesforce,
		Data: SalesforceSyncPayload{
			CPF:    cpf,
			Evento: SalesforceWebhookEventAtualizacao,
			Dados:  json.RawMessage(`{}`),
		},
	}
	require.NoError(t, worker.handleSalesforceSyncJob(context.Background(), job))

	count, err := worker.mongo.Collection(config.AppConfig.SelfDeclaredCollection).
		CountDocuments(context.Background(), bson.M{"cpf": cpf})
	require.NoError(t, err)
	assert.Equal(t, int64(0), count)
}

func TestHandleSalesforceSyncJob_InvalidPayloadWhitespaceDados(t *testing.T) {
	worker, _, cleanup := setupSyncWorkerTest(t)
	defer cleanup()

	job := &SyncJob{
		ID:         "job-sf-whitespace-dados",
		Type:       SalesforceSyncQueue,
		Key:        "14202478754",
		Collection: SalesforceSyncQueue,
		Origin:     SyncOriginSalesforce,
		Data: SalesforceSyncPayload{
			CPF:    "14202478754",
			Evento: SalesforceWebhookEventAtualizacao,
			Dados:  json.RawMessage(`   `),
		},
	}
	err := worker.handleSalesforceSyncJob(context.Background(), job)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid salesforce_sync")
}

func TestHandleSalesforceSyncJob_InvalidPayloadInvalidEvento(t *testing.T) {
	worker, _, cleanup := setupSyncWorkerTest(t)
	defer cleanup()

	job := &SyncJob{
		ID:         "job-sf-bad-evento",
		Type:       SalesforceSyncQueue,
		Key:        "14202478754",
		Collection: SalesforceSyncQueue,
		Origin:     SyncOriginSalesforce,
		Data: SalesforceSyncPayload{
			CPF:    "14202478754",
			Evento: "invalido",
			Dados:  json.RawMessage(`{"email":"a@test.com"}`),
		},
	}
	err := worker.handleSalesforceSyncJob(context.Background(), job)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "evento")
}

func TestHandleSalesforceSyncJob_InvalidPayloadMissingCPF(t *testing.T) {
	worker, _, cleanup := setupSyncWorkerTest(t)
	defer cleanup()

	job := &SyncJob{
		ID:         "job-sf-no-cpf",
		Type:       SalesforceSyncQueue,
		Collection: SalesforceSyncQueue,
		Origin:     SyncOriginSalesforce,
		Data: SalesforceSyncPayload{
			Evento: SalesforceWebhookEventAtualizacao,
			Dados:  json.RawMessage(`{"email":"a@test.com"}`),
		},
	}
	err := worker.handleSalesforceSyncJob(context.Background(), job)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid salesforce_sync payload")
}

func TestHandleSalesforceSyncJob_EnderecoPartialMerge(t *testing.T) {
	worker, _, cleanup := setupSyncWorkerTest(t)
	defer cleanup()

	if config.AppConfig.SelfDeclaredCollection == "" {
		config.AppConfig.SelfDeclaredCollection = "self_declared"
	}

	cpf := "52998224725"
	logradouro := "Rua Antiga"
	cidade := "Niterói"
	estado := "RJ"
	cep := "24000000"
	_, err := worker.mongo.Collection(config.AppConfig.SelfDeclaredCollection).InsertOne(context.Background(), models.SelfDeclaredData{
		CPF: cpf,
		Endereco: &models.Endereco{
			Principal: &models.EnderecoPrincipal{
				Logradouro: &logradouro,
				Municipio:  &cidade,
				Estado:     &estado,
				CEP:        &cep,
			},
		},
	})
	require.NoError(t, err)

	job := &SyncJob{
		ID:         "job-sf-endereco-partial",
		Type:       SalesforceSyncQueue,
		Key:        cpf,
		Collection: SalesforceSyncQueue,
		Origin:     SyncOriginSalesforce,
		Data: SalesforceSyncPayload{
			CPF:    cpf,
			Evento: SalesforceWebhookEventAtualizacao,
			Dados:  json.RawMessage(`{"endereco":{"cidade":"Rio de Janeiro"}}`),
		},
	}
	require.NoError(t, worker.handleSalesforceSyncJob(context.Background(), job))

	var sd models.SelfDeclaredData
	require.NoError(t, worker.mongo.Collection(config.AppConfig.SelfDeclaredCollection).
		FindOne(context.Background(), bson.M{"cpf": cpf}).Decode(&sd))
	require.NotNil(t, sd.Endereco)
	require.NotNil(t, sd.Endereco.Principal)
	assert.Equal(t, "Rua Antiga", *sd.Endereco.Principal.Logradouro)
	assert.Equal(t, "Rio de Janeiro", *sd.Endereco.Principal.Municipio)
	assert.Equal(t, "RJ", *sd.Endereco.Principal.Estado)
	assert.Equal(t, "24000000", *sd.Endereco.Principal.CEP)
}

func TestHandleSalesforceSyncJob_TelefoneNullClears(t *testing.T) {
	worker, _, cleanup := setupSyncWorkerTest(t)
	defer cleanup()

	if config.AppConfig.SelfDeclaredCollection == "" {
		config.AppConfig.SelfDeclaredCollection = "self_declared"
	}

	cpf := "52998224725"
	valor := "988888888"
	ddd := "21"
	ddi := "55"
	_, err := worker.mongo.Collection(config.AppConfig.SelfDeclaredCollection).InsertOne(context.Background(), models.SelfDeclaredData{
		CPF: cpf,
		Telefone: &models.Telefone{
			Principal: &models.TelefonePrincipal{DDI: &ddi, DDD: &ddd, Valor: &valor},
		},
	})
	require.NoError(t, err)

	job := &SyncJob{
		ID:         "job-sf-tel-null",
		Type:       SalesforceSyncQueue,
		Key:        cpf,
		Collection: SalesforceSyncQueue,
		Origin:     SyncOriginSalesforce,
		Data: SalesforceSyncPayload{
			CPF:    cpf,
			Evento: SalesforceWebhookEventAtualizacao,
			Dados:  json.RawMessage(`{"telefone1":null}`),
		},
	}
	require.NoError(t, worker.handleSalesforceSyncJob(context.Background(), job))

	var sd models.SelfDeclaredData
	require.NoError(t, worker.mongo.Collection(config.AppConfig.SelfDeclaredCollection).
		FindOne(context.Background(), bson.M{"cpf": cpf}).Decode(&sd))
	assert.Nil(t, sd.Telefone)
}

func TestHandleSalesforceSyncJob_UpsertWhenNoExistingDocument(t *testing.T) {
	worker, _, cleanup := setupSyncWorkerTest(t)
	defer cleanup()

	if config.AppConfig.SelfDeclaredCollection == "" {
		config.AppConfig.SelfDeclaredCollection = "self_declared"
	}

	cpf := "11144477735"
	job := &SyncJob{
		ID:         "job-sf-upsert",
		Type:       SalesforceSyncQueue,
		Key:        cpf,
		Collection: SalesforceSyncQueue,
		Origin:     SyncOriginSalesforce,
		Data: SalesforceSyncPayload{
			CPF:    cpf,
			Evento: SalesforceWebhookEventAtualizacao,
			Dados:  json.RawMessage(`{"genero":"Mulher_cisgenero"}`),
		},
	}
	require.NoError(t, worker.handleSalesforceSyncJob(context.Background(), job))

	var sd models.SelfDeclaredData
	require.NoError(t, worker.mongo.Collection(config.AppConfig.SelfDeclaredCollection).
		FindOne(context.Background(), bson.M{"cpf": cpf}).Decode(&sd))
	require.NotNil(t, sd.Genero)
	assert.Equal(t, "Mulher cisgênero", *sd.Genero)
}

func TestStampSalesforceUpdatedAt_CASRejectsOlder(t *testing.T) {
	worker, _, cleanup := setupSyncWorkerTest(t)
	defer cleanup()

	if config.AppConfig.SelfDeclaredCollection == "" {
		config.AppConfig.SelfDeclaredCollection = "self_declared"
	}

	cpf := "11144477735"
	newer := time.Date(2026, 8, 27, 18, 0, 0, 0, time.UTC)
	older := time.Date(2026, 8, 27, 17, 0, 0, 0, time.UTC)
	_, err := worker.mongo.Collection(config.AppConfig.SelfDeclaredCollection).InsertOne(context.Background(), models.SelfDeclaredData{
		CPF:                 cpf,
		SalesforceUpdatedAt: &newer,
	})
	require.NoError(t, err)

	require.NoError(t, worker.stampSalesforceUpdatedAt(context.Background(), cpf, &older, time.Now().UTC()))

	var sd models.SelfDeclaredData
	require.NoError(t, worker.mongo.Collection(config.AppConfig.SelfDeclaredCollection).
		FindOne(context.Background(), bson.M{"cpf": cpf}).Decode(&sd))
	require.NotNil(t, sd.SalesforceUpdatedAt)
	assert.True(t, sd.SalesforceUpdatedAt.Equal(newer))
}

func TestApplySalesforceDelta_ConcurrentOutOfOrderSameCPF(t *testing.T) {
	workerA, _, cleanup := setupSyncWorkerTest(t)
	defer cleanup()
	workerB := NewSyncWorker(workerA.redis, workerA.mongo, 2, workerA.logger, workerA.metrics, workerA.degradedMode)

	if config.AppConfig.SelfDeclaredCollection == "" {
		config.AppConfig.SelfDeclaredCollection = "self_declared"
	}

	cpf := "14202478754"
	t1 := "2026-08-27T17:00:00Z"
	t2 := "2026-08-27T18:00:00Z"

	for i := 0; i < 8; i++ {
		_, _ = workerA.mongo.Collection(config.AppConfig.SelfDeclaredCollection).DeleteMany(context.Background(), bson.M{"cpf": cpf})
		_ = workerA.redis.Del(context.Background(), salesforceInboundLockKey(cpf)).Err()

		var wg sync.WaitGroup
		wg.Add(2)
		errs := make(chan error, 2)
		go func() {
			defer wg.Done()
			errs <- workerA.applySalesforceDelta(context.Background(), cpf, SalesforceWebhookEventAtualizacao, t1,
				json.RawMessage(`{"email":"older@test.com"}`), time.Now().UTC())
		}()
		go func() {
			defer wg.Done()
			errs <- workerB.applySalesforceDelta(context.Background(), cpf, SalesforceWebhookEventAtualizacao, t2,
				json.RawMessage(`{"email":"newer@test.com"}`), time.Now().UTC())
		}()
		wg.Wait()
		close(errs)
		for err := range errs {
			require.NoError(t, err)
		}

		var sd models.SelfDeclaredData
		require.NoError(t, workerA.mongo.Collection(config.AppConfig.SelfDeclaredCollection).
			FindOne(context.Background(), bson.M{"cpf": cpf}).Decode(&sd))
		require.NotNil(t, sd.Email)
		require.NotNil(t, sd.Email.Principal)
		require.NotNil(t, sd.Email.Principal.Valor)
		assert.Equal(t, "newer@test.com", *sd.Email.Principal.Valor, "iteration %d: older concurrent event must not win", i)
		require.NotNil(t, sd.SalesforceUpdatedAt)
		assert.Equal(t, t2, sd.SalesforceUpdatedAt.UTC().Format(time.RFC3339))
	}
}

func TestApplySalesforceDelta_OlderEventBlockedWhileNewerHoldsLock(t *testing.T) {
	worker, _, cleanup := setupSyncWorkerTest(t)
	defer cleanup()

	if config.AppConfig.SelfDeclaredCollection == "" {
		config.AppConfig.SelfDeclaredCollection = "self_declared"
	}

	cpf := "14202478754"
	newer := time.Date(2026, 8, 27, 18, 0, 0, 0, time.UTC)
	require.NoError(t, worker.applySalesforceDelta(context.Background(), cpf, SalesforceWebhookEventAtualizacao,
		"2026-08-27T18:00:00Z", json.RawMessage(`{"email":"newer@test.com"}`), time.Now().UTC()))

	lockKey := salesforceInboundLockKey(cpf)
	ok, err := worker.redis.SetNX(context.Background(), lockKey, "test", salesforceInboundLockTTL).Result()
	require.NoError(t, err)
	require.True(t, ok)

	done := make(chan error, 1)
	go func() {
		done <- worker.applySalesforceDelta(context.Background(), cpf, SalesforceWebhookEventAtualizacao,
			"2026-08-27T17:00:00Z", json.RawMessage(`{"email":"older@test.com"}`), time.Now().UTC())
	}()

	select {
	case <-done:
		t.Fatal("older apply must wait on inbound lock held by test")
	case <-time.After(150 * time.Millisecond):
	}

	var sd models.SelfDeclaredData
	require.NoError(t, worker.mongo.Collection(config.AppConfig.SelfDeclaredCollection).
		FindOne(context.Background(), bson.M{"cpf": cpf}).Decode(&sd))
	assert.Equal(t, "newer@test.com", *sd.Email.Principal.Valor)

	require.NoError(t, worker.redis.Del(context.Background(), lockKey).Err())
	require.NoError(t, <-done)

	require.NoError(t, worker.mongo.Collection(config.AppConfig.SelfDeclaredCollection).
		FindOne(context.Background(), bson.M{"cpf": cpf}).Decode(&sd))
	assert.Equal(t, "newer@test.com", *sd.Email.Principal.Valor)
	require.NotNil(t, sd.SalesforceUpdatedAt)
	assert.True(t, sd.SalesforceUpdatedAt.Equal(newer))
}

func TestSalesforceSyncQueue_CrashRecoveryRequeuesInflight(t *testing.T) {
	worker, _, cleanup := setupSyncWorkerTest(t)
	defer cleanup()

	ctx := context.Background()
	queueKey := syncQueueKey(SalesforceSyncQueue)
	processingKey := syncProcessingKey(SalesforceSyncQueue)
	claimKey := syncProcessingClaimKey(SalesforceSyncQueue)
	_ = worker.redis.Del(ctx, queueKey, processingKey, claimKey)

	job := SyncJob{
		ID:         "sf-crash-1",
		Type:       SalesforceSyncQueue,
		Key:        "14202478754",
		Collection: SalesforceSyncQueue,
		Origin:     SyncOriginSalesforce,
		Data: SalesforceSyncPayload{
			CPF:    "14202478754",
			Evento: SalesforceWebhookEventAtualizacao,
			Dados:  json.RawMessage(`{"email":"crash@test.com"}`),
		},
		Timestamp:  time.Now().UTC(),
		MaxRetries: 3,
	}
	raw, err := json.Marshal(job)
	require.NoError(t, err)
	require.NoError(t, worker.redis.LPush(ctx, queueKey, string(raw)).Err())

	claimed, err := worker.claimReliableJob(ctx, SalesforceSyncQueue)
	require.NoError(t, err)
	assert.Equal(t, string(raw), claimed)

	// Simulate crash before ack: payload stays inflight with a stale claim score.
	require.NoError(t, worker.redis.ZAdd(ctx, claimKey, redis.Z{
		Score: float64(time.Now().Add(-10 * time.Minute).Unix()), Member: claimed,
	}).Err())

	worker.recoverStaleInflightJobs()

	n, err := worker.redis.LLen(ctx, queueKey).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(1), n, "stale salesforce_sync inflight must return to the work queue")
	procLen, err := worker.redis.LLen(ctx, processingKey).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(0), procLen)
}

func TestStampSalesforceUpdatedAt_CASAcceptsNewerAndRejectsEqual(t *testing.T) {
	worker, _, cleanup := setupSyncWorkerTest(t)
	defer cleanup()

	if config.AppConfig.SelfDeclaredCollection == "" {
		config.AppConfig.SelfDeclaredCollection = "self_declared"
	}

	cpf := "11144477735"
	older := time.Date(2026, 8, 27, 17, 0, 0, 0, time.UTC)
	newer := time.Date(2026, 8, 27, 18, 0, 0, 0, time.UTC)
	_, err := worker.mongo.Collection(config.AppConfig.SelfDeclaredCollection).InsertOne(context.Background(), models.SelfDeclaredData{
		CPF:                 cpf,
		SalesforceUpdatedAt: &older,
	})
	require.NoError(t, err)

	require.NoError(t, worker.stampSalesforceUpdatedAt(context.Background(), cpf, &newer, time.Now().UTC()))

	var sd models.SelfDeclaredData
	require.NoError(t, worker.mongo.Collection(config.AppConfig.SelfDeclaredCollection).
		FindOne(context.Background(), bson.M{"cpf": cpf}).Decode(&sd))
	require.NotNil(t, sd.SalesforceUpdatedAt)
	assert.True(t, sd.SalesforceUpdatedAt.Equal(newer))

	same := newer
	require.NoError(t, worker.stampSalesforceUpdatedAt(context.Background(), cpf, &same, time.Now().UTC()))
	require.NoError(t, worker.mongo.Collection(config.AppConfig.SelfDeclaredCollection).
		FindOne(context.Background(), bson.M{"cpf": cpf}).Decode(&sd))
	require.NotNil(t, sd.SalesforceUpdatedAt)
	assert.True(t, sd.SalesforceUpdatedAt.Equal(newer), "equal updatedAt must not rewrite the watermark")
}

func TestApplySalesforceDelta_DelayedOlderRetryAfterNewerCommitted(t *testing.T) {
	worker, _, cleanup := setupSyncWorkerTest(t)
	defer cleanup()

	if config.AppConfig.SelfDeclaredCollection == "" {
		config.AppConfig.SelfDeclaredCollection = "self_declared"
	}

	cpf := "14202478754"
	require.NoError(t, worker.applySalesforceDelta(context.Background(), cpf, SalesforceWebhookEventAtualizacao,
		"2026-08-27T18:00:00Z", json.RawMessage(`{"email":"newer@test.com"}`), time.Now().UTC()))

	require.NoError(t, worker.applySalesforceDelta(context.Background(), cpf, SalesforceWebhookEventAtualizacao,
		"2026-08-27T17:00:00Z", json.RawMessage(`{"email":"older-retry@test.com"}`), time.Now().UTC()))

	var sd models.SelfDeclaredData
	require.NoError(t, worker.mongo.Collection(config.AppConfig.SelfDeclaredCollection).
		FindOne(context.Background(), bson.M{"cpf": cpf}).Decode(&sd))
	require.NotNil(t, sd.Email)
	require.NotNil(t, sd.Email.Principal)
	require.NotNil(t, sd.Email.Principal.Valor)
	assert.Equal(t, "newer@test.com", *sd.Email.Principal.Valor)
	require.NotNil(t, sd.SalesforceUpdatedAt)
	assert.Equal(t, "2026-08-27T18:00:00Z", sd.SalesforceUpdatedAt.UTC().Format(time.RFC3339))
}

func TestEnqueueSalesforceSyncJob_UsesReliableQueueAndClaim(t *testing.T) {
	worker, _, cleanup := setupSyncWorkerTest(t)
	defer cleanup()

	ctx := context.Background()
	queueKey := syncQueueKey(SalesforceSyncQueue)
	processingKey := syncProcessingKey(SalesforceSyncQueue)
	claimKey := syncProcessingClaimKey(SalesforceSyncQueue)
	_ = worker.redis.Del(ctx, queueKey, processingKey, claimKey)

	require.NoError(t, EnqueueSalesforceSyncJob(ctx, worker.redis, "14202478754",
		SalesforceWebhookEventAtualizacao, "2026-08-27T18:00:00Z",
		json.RawMessage(`{"email":"reliable@test.com"}`)))

	legacyLen, err := worker.redis.LLen(ctx, "sync:queue:"+SalesforceSyncQueue).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(0), legacyLen, "must not enqueue on the legacy non-hash-tagged key")

	n, err := worker.redis.LLen(ctx, queueKey).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(1), n)

	claimed, err := worker.claimReliableJob(ctx, SalesforceSyncQueue)
	require.NoError(t, err)
	require.NotEmpty(t, claimed)

	procLen, err := worker.redis.LLen(ctx, processingKey).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(1), procLen)
	_, err = worker.redis.ZScore(ctx, claimKey, claimed).Result()
	require.NoError(t, err)

	var job SyncJob
	require.NoError(t, json.Unmarshal([]byte(claimed), &job))
	assert.Equal(t, SalesforceSyncQueue, job.Type)
	assert.Equal(t, "14202478754", job.Key)
	assert.Equal(t, SyncOriginSalesforce, job.Origin)

	require.NoError(t, worker.ackReliableJob(ctx, SalesforceSyncQueue, claimed))
	procLen, err = worker.redis.LLen(ctx, processingKey).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(0), procLen)
}

func TestEnqueueSalesforcePushJob_UsesReliableQueueAndClaim(t *testing.T) {
	worker, _, cleanup := setupSyncWorkerTest(t)
	defer cleanup()

	ctx := context.Background()
	queueKey := syncQueueKey(SalesforcePushQueue)
	processingKey := syncProcessingKey(SalesforcePushQueue)
	_ = worker.redis.Del(ctx, queueKey, processingKey, syncProcessingClaimKey(SalesforcePushQueue))

	require.NoError(t, EnqueueSalesforcePushJob(ctx, worker.redis, "14202478754", "user-jwt-for-push"))

	legacyLen, err := worker.redis.LLen(ctx, "sync:queue:"+SalesforcePushQueue).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(0), legacyLen)

	n, err := worker.redis.LLen(ctx, queueKey).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(1), n)

	claimed, err := worker.claimReliableJob(ctx, SalesforcePushQueue)
	require.NoError(t, err)
	require.NotEmpty(t, claimed)
	assert.NotContains(t, claimed, "user-jwt-for-push")

	procLen, err := worker.redis.LLen(ctx, processingKey).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(1), procLen)
	require.NoError(t, worker.ackReliableJob(ctx, SalesforcePushQueue, claimed))
}

func TestSalesforcePushQueue_CrashRecoveryRequeuesInflight(t *testing.T) {
	worker, _, cleanup := setupSyncWorkerTest(t)
	defer cleanup()

	ctx := context.Background()
	queueKey := syncQueueKey(SalesforcePushQueue)
	processingKey := syncProcessingKey(SalesforcePushQueue)
	claimKey := syncProcessingClaimKey(SalesforcePushQueue)
	_ = worker.redis.Del(ctx, queueKey, processingKey, claimKey)

	require.NoError(t, EnqueueSalesforcePushJob(ctx, worker.redis, "14202478754", "user-jwt"))
	claimed, err := worker.claimReliableJob(ctx, SalesforcePushQueue)
	require.NoError(t, err)
	require.NotEmpty(t, claimed)

	require.NoError(t, worker.redis.ZAdd(ctx, claimKey, redis.Z{
		Score: float64(time.Now().Add(-10 * time.Minute).Unix()), Member: claimed,
	}).Err())

	worker.recoverStaleInflightJobs()

	n, err := worker.redis.LLen(ctx, queueKey).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(1), n, "stale salesforce_push inflight must return to the work queue")
	procLen, err := worker.redis.LLen(ctx, processingKey).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(0), procLen)
}

func TestSalesforceSyncQueue_RecoverSkipsFreshClaims(t *testing.T) {
	worker, _, cleanup := setupSyncWorkerTest(t)
	defer cleanup()

	ctx := context.Background()
	queueKey := syncQueueKey(SalesforceSyncQueue)
	processingKey := syncProcessingKey(SalesforceSyncQueue)
	claimKey := syncProcessingClaimKey(SalesforceSyncQueue)
	_ = worker.redis.Del(ctx, queueKey, processingKey, claimKey)

	require.NoError(t, EnqueueSalesforceSyncJob(ctx, worker.redis, "14202478754",
		SalesforceWebhookEventAtualizacao, "", json.RawMessage(`{"email":"fresh@test.com"}`)))
	claimed, err := worker.claimReliableJob(ctx, SalesforceSyncQueue)
	require.NoError(t, err)
	require.NotEmpty(t, claimed)

	worker.recoverStaleInflightJobs()

	procLen, err := worker.redis.LLen(ctx, processingKey).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(1), procLen, "fresh claim must stay in processing")
	queueLen, err := worker.redis.LLen(ctx, queueKey).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(0), queueLen)
}

func TestSalesforceSyncQueue_ProcessClaimedJobAcksInflight(t *testing.T) {
	worker, _, cleanup := setupSyncWorkerTest(t)
	defer cleanup()

	if config.AppConfig.SelfDeclaredCollection == "" {
		config.AppConfig.SelfDeclaredCollection = "self_declared"
	}

	ctx := context.Background()
	queueKey := syncQueueKey(SalesforceSyncQueue)
	processingKey := syncProcessingKey(SalesforceSyncQueue)
	claimKey := syncProcessingClaimKey(SalesforceSyncQueue)
	_ = worker.redis.Del(ctx, queueKey, processingKey, claimKey)

	require.NoError(t, EnqueueSalesforceSyncJob(ctx, worker.redis, "14202478754",
		SalesforceWebhookEventAtualizacao, "2026-08-27T19:00:00Z",
		json.RawMessage(`{"email":"acked@test.com"}`)))

	job, err := worker.getJobNonBlocking(SalesforceSyncQueue)
	require.NoError(t, err)
	require.NotNil(t, job)
	assert.True(t, job.fromInflight)
	assert.NotEmpty(t, job.rawRedisPayload)

	worker.processJob(job)

	procLen, err := worker.redis.LLen(ctx, processingKey).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(0), procLen, "successful process must ack inflight")

	var sd models.SelfDeclaredData
	require.NoError(t, worker.mongo.Collection(config.AppConfig.SelfDeclaredCollection).
		FindOne(ctx, bson.M{"cpf": "14202478754"}).Decode(&sd))
	require.NotNil(t, sd.Email)
	require.NotNil(t, sd.Email.Principal)
	require.NotNil(t, sd.Email.Principal.Valor)
	assert.Equal(t, "acked@test.com", *sd.Email.Principal.Valor)
}
