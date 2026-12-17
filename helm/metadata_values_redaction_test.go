// Copyright IBM Corp. 2017, 2026
// SPDX-License-Identifier: MPL-2.0

package helm

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/release"
	helmtime "helm.sh/helm/v3/pkg/time"
)

type fakePrivateState struct {
	data map[string][]byte
}

func (f *fakePrivateState) GetKey(_ context.Context, key string) ([]byte, diag.Diagnostics) {
	if f == nil || f.data == nil {
		return nil, nil
	}
	return f.data[key], nil
}

func (f *fakePrivateState) SetKey(_ context.Context, key string, value []byte) diag.Diagnostics {
	if f.data == nil {
		f.data = make(map[string][]byte)
	}
	if len(value) == 0 {
		delete(f.data, key)
		return nil
	}
	f.data[key] = value
	return nil
}

func TestCloakedValuesJSON_RedactsListIndexPaths(t *testing.T) {
	config := map[string]interface{}{
		"extraEnv": []interface{}{
			map[string]interface{}{"name": "PUBLIC_URL", "value": "https://example.test"},
			map[string]interface{}{"name": "API_KEY", "value": "sk-canary-12345"},
		},
		"secrets": map[string]interface{}{"password": "correct-horse-battery-staple"},
	}
	state := &HelmReleaseModel{SetSensitive: setSensitiveList(t,
		sensitiveEntry("extraEnv[1].value", "sk-canary-12345"),
		sensitiveEntry("secrets.password", "correct-horse-battery-staple"),
	)}

	got, err := cloakedValuesJSON(context.Background(), config, state)
	require.NoError(t, err)

	assert.NotContains(t, got, "sk-canary-12345")
	assert.NotContains(t, got, "correct-horse-battery-staple")
	assert.Contains(t, got, "https://example.test")
	assert.Equal(t, "sk-canary-12345", config["extraEnv"].([]interface{})[1].(map[string]interface{})["value"], "the release config must not be modified")
}

func TestMetadataValuesIsSensitive(t *testing.T) {
	resp := &resource.SchemaResponse{}
	NewHelmRelease().Schema(context.Background(), resource.SchemaRequest{}, resp)
	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)

	metadata, ok := resp.Schema.Attributes["metadata"].(schema.SingleNestedAttribute)
	require.True(t, ok)
	values, ok := metadata.Attributes["values"].(schema.StringAttribute)
	require.True(t, ok)
	assert.True(t, values.Sensitive)
}

func TestUnknownMetadata_IsKnownWithUnknownAttributes(t *testing.T) {
	md := unknownMetadata()

	require.False(t, md.IsUnknown())
	require.False(t, md.IsNull())
	assert.Equal(t, metadataAttrTypes(), md.AttributeTypes(context.Background()))
	for name, v := range md.Attributes() {
		assert.True(t, v.IsUnknown(), "metadata.%s should be unknown", name)
	}
}

func TestCloakedValuesJSONWithPaths_ReadWithoutConfigValues(t *testing.T) {
	config := map[string]interface{}{
		"label": "one",
		"extraEnv": []interface{}{
			map[string]interface{}{"name": "PUBLIC_URL", "value": "https://example.test"},
			map[string]interface{}{"name": "OAUTH_CLIENT_SECRET", "value": "dummy-wo-listidx-SECRET-111"},
		},
		"secrets": map[string]interface{}{
			"DB_PASSWORD": "dummy-wo-mappath-SECRET-222",
			"PUBLIC_KEY":  "visible-key",
		},
		"matrix": []interface{}{
			[]interface{}{
				map[string]interface{}{"token": "visible"},
				map[string]interface{}{"token": "dummy-wo-nested-SECRET-333"},
			},
		},
		"annotations": map[string]interface{}{
			"prometheus.io/token": "dummy-wo-escaped-SECRET-444",
		},
		"items": []interface{}{"dummy-wo-slice-SECRET-555", "public-item"},
	}

	// Simulate Read: state has no SetSensitive or SetWO values, only recorded paths.
	state := &HelmReleaseModel{
		SetSensitive: types.ListNull(setResourceObjectType),
		SetWO:        types.ListNull(setResourceObjectType),
	}
	woPaths := []string{
		"extraEnv[1].value",
		"secrets.DB_PASSWORD",
		"matrix[0][1].token",
		`annotations.prometheus\.io/token`,
		"items[0]",
	}

	got, err := cloakedValuesJSONWithPaths(context.Background(), config, state, woPaths)
	require.NoError(t, err)

	assert.NotContains(t, got, "dummy-wo-listidx-SECRET-111")
	assert.NotContains(t, got, "dummy-wo-mappath-SECRET-222")
	assert.NotContains(t, got, "dummy-wo-nested-SECRET-333")
	assert.NotContains(t, got, "dummy-wo-escaped-SECRET-444")
	assert.NotContains(t, got, "dummy-wo-slice-SECRET-555")
	assert.Contains(t, got, "https://example.test")
	assert.Contains(t, got, "visible-key")
	assert.Contains(t, got, "public-item")
	assert.Contains(t, got, "(sensitive value)")

	// Original slices and maps must not be mutated.
	assert.Equal(t, "dummy-wo-listidx-SECRET-111", config["extraEnv"].([]interface{})[1].(map[string]interface{})["value"])
	assert.Equal(t, "dummy-wo-slice-SECRET-555", config["items"].([]interface{})[0])
}

func TestApplyWriteOnlyValues_PreservesExistingListEntries(t *testing.T) {
	model := &HelmReleaseModel{
		Values: types.ListValueMust(types.StringType, []attr.Value{
			types.StringValue("extraEnv:\n  - name: PUBLIC\n    value: visible\n  - name: OAUTH_CLIENT_SECRET\n  - name: AFTER\n    value: still-here\n"),
		}),
		Set: types.ListValueMust(setResourceObjectType, []attr.Value{
			types.ObjectValueMust(setResourceObjectType.AttrTypes, map[string]attr.Value{
				"name":  types.StringValue("label"),
				"type":  types.StringValue(""),
				"value": types.StringValue("two"),
			}),
		}),
		SetList: types.ListNull(types.ObjectType{AttrTypes: map[string]attr.Type{
			"name":  types.StringType,
			"value": types.ListType{ElemType: types.StringType},
		}}),
		SetSensitive: types.ListNull(setResourceObjectType),
	}

	values, diags := getValues(context.Background(), model)
	require.False(t, diags.HasError(), "%v", diags)

	woConfig := &HelmReleaseModel{
		SetWO: setSensitiveList(t,
			sensitiveEntry("extraEnv[1].value", "dummy-wo-listidx-SECRET-999"),
			sensitiveEntry("secrets.DB_PASSWORD", "dummy-wo-mappath-SECRET-888"),
		),
	}
	diags = applyWriteOnlyValues(context.Background(), woConfig, values)
	require.False(t, diags.HasError(), "%v", diags)

	extraEnv, ok := values["extraEnv"].([]interface{})
	require.True(t, ok)
	require.Len(t, extraEnv, 3)
	assert.Equal(t, map[string]interface{}{"name": "PUBLIC", "value": "visible"}, extraEnv[0])
	assert.Equal(t, map[string]interface{}{"name": "OAUTH_CLIENT_SECRET", "value": "dummy-wo-listidx-SECRET-999"}, extraEnv[1])
	assert.Equal(t, map[string]interface{}{"name": "AFTER", "value": "still-here"}, extraEnv[2])
	assert.Equal(t, "two", values["label"])
	assert.Equal(t, map[string]interface{}{"DB_PASSWORD": "dummy-wo-mappath-SECRET-888"}, values["secrets"])
}

func TestPrivateSetWOPaths_StoresOnlyNames(t *testing.T) {
	ctx := context.Background()
	priv := &fakePrivateState{}

	woConfig := &HelmReleaseModel{
		SetWO: setSensitiveList(t,
			sensitiveEntry("extraEnv[1].value", "super-secret-do-not-store"),
			sensitiveEntry("secrets.DB_PASSWORD", "another-secret-do-not-store"),
			sensitiveEntry("extraEnv[1].value", "super-secret-do-not-store"),
		),
	}
	paths, diags := extractSetWOPaths(ctx, woConfig)
	require.False(t, diags.HasError(), "%v", diags)
	assert.Equal(t, []string{"extraEnv[1].value", "secrets.DB_PASSWORD"}, paths)

	diags = setPrivateSetWOPaths(ctx, priv, paths)
	require.False(t, diags.HasError(), "%v", diags)
	raw := string(priv.data[privateSetWOPathsKey])
	assert.NotContains(t, raw, "super-secret-do-not-store")
	assert.NotContains(t, raw, "another-secret-do-not-store")

	got, diags := getPrivateSetWOPaths(ctx, priv)
	require.False(t, diags.HasError(), "%v", diags)
	assert.Equal(t, []string{"extraEnv[1].value", "secrets.DB_PASSWORD"}, got)

	// Clearing paths removes the private state entry.
	diags = setPrivateSetWOPaths(ctx, priv, nil)
	require.False(t, diags.HasError(), "%v", diags)
	got, diags = getPrivateSetWOPaths(ctx, priv)
	require.False(t, diags.HasError(), "%v", diags)
	assert.Empty(t, got)
}

func TestSetReleaseAttributesWithWO_ReadWithoutConfigValues(t *testing.T) {
	ctx := context.Background()
	now := helmtime.Now()
	rel := &release.Release{
		Name:      "demo",
		Namespace: "default",
		Version:   1,
		Chart: &chart.Chart{
			Metadata: &chart.Metadata{Name: "test", Version: "0.1.0", AppVersion: "1.0.0"},
		},
		Config: map[string]interface{}{
			"label": "one",
			"extraEnv": []interface{}{
				map[string]interface{}{"name": "PUBLIC", "value": "visible"},
				map[string]interface{}{"name": "OAUTH", "value": "dummy-wo-listidx-SECRET-read"},
			},
			"secrets": map[string]interface{}{"DB_PASSWORD": "dummy-wo-mappath-SECRET-read"},
		},
		Manifest: "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: demo\nspec:\n  template:\n    spec:\n      containers:\n      - name: app\n        env:\n        - name: OAUTH\n          value: \"dummy-wo-listidx-SECRET-read\"\n",
		Info: &release.Info{
			Status:        release.StatusDeployed,
			FirstDeployed: now,
			LastDeployed:  now,
		},
	}

	makeIdentity := func() *tfsdk.ResourceIdentity {
		idSchemaResp := &resource.IdentitySchemaResponse{}
		NewHelmRelease().(*HelmRelease).IdentitySchema(ctx, resource.IdentitySchemaRequest{}, idSchemaResp)
		return &tfsdk.ResourceIdentity{
			Schema: idSchemaResp.IdentitySchema,
			Raw: tftypes.NewValue(idSchemaResp.IdentitySchema.Type().TerraformType(ctx), map[string]tftypes.Value{
				"namespace":    tftypes.NewValue(tftypes.String, nil),
				"release_name": tftypes.NewValue(tftypes.String, nil),
			}),
		}
	}

	t.Run("Read with set_wo_revision > 0 and no private state (upgrade from 3.3.1)", func(t *testing.T) {
		state := &HelmReleaseModel{
			SetWORevision: types.Int64Value(1),
			SetSensitive:  types.ListNull(setResourceObjectType),
			Manifest:      types.StringNull(),
			Resources:     types.MapNull(types.StringType),
		}
		meta := &Meta{Experiments: map[string]bool{}}
		diags := setReleaseAttributesWithWO(ctx, state, makeIdentity(), rel, meta, nil, nil, true, true)
		require.False(t, diags.HasError(), "%v", diags)

		var md releaseMetaData
		require.False(t, state.Metadata.As(ctx, &md, basetypes.ObjectAsOptions{}).HasError())
		assert.Equal(t, "{}", md.Values.ValueString())
	})

	t.Run("Read after removing set_wo_revision with reuse_values keeps metadata.values empty via private state", func(t *testing.T) {
		state := &HelmReleaseModel{
			SetWORevision: types.Int64Null(),
			SetSensitive:  types.ListNull(setResourceObjectType),
			Manifest:      types.StringValue(`{"deployment/apps/v1/demo":{"redacted":true}}`),
			Resources:     types.MapValueMust(types.StringType, map[string]attr.Value{"k": types.StringValue("redacted")}),
		}
		meta := &Meta{Experiments: map[string]bool{"manifest": true}}
		woPaths := []string{"extraEnv[1].value", "secrets.DB_PASSWORD"}
		diags := setReleaseAttributesWithWO(ctx, state, makeIdentity(), rel, meta, woPaths, nil, len(woPaths) > 0, true)
		require.False(t, diags.HasError(), "%v", diags)

		var md releaseMetaData
		require.False(t, state.Metadata.As(ctx, &md, basetypes.ObjectAsOptions{}).HasError())
		assert.Equal(t, "{}", md.Values.ValueString())
		// Prior redacted manifest/resources must not be overwritten during Read without config.
		assert.NotContains(t, state.Manifest.ValueString(), "dummy-wo-listidx-SECRET-read")
		assert.Equal(t, `{"deployment/apps/v1/demo":{"redacted":true}}`, state.Manifest.ValueString())
		assert.Equal(t, "redacted", state.Resources.Elements()["k"].(types.String).ValueString())
	})
}

func TestValidateConfig_SetWORequiresRevision(t *testing.T) {
	ctx := context.Background()
	r := NewHelmRelease().(*HelmRelease)
	schemaResp := &resource.SchemaResponse{}
	r.Schema(ctx, resource.SchemaRequest{}, schemaResp)

	setWOObjType := tftypes.Object{AttributeTypes: map[string]tftypes.Type{
		"name":  tftypes.String,
		"value": tftypes.String,
		"type":  tftypes.String,
	}}
	buildConfig := func(setWO []tftypes.Value, rev interface{}) tfsdk.Config {
		rawAttrs := map[string]tftypes.Value{}
		for name, a := range schemaResp.Schema.Attributes {
			rawAttrs[name] = tftypes.NewValue(a.GetType().TerraformType(ctx), nil)
		}
		rawAttrs["name"] = tftypes.NewValue(tftypes.String, "demo")
		rawAttrs["chart"] = tftypes.NewValue(tftypes.String, "./chart")
		if setWO != nil {
			rawAttrs["set_wo"] = tftypes.NewValue(tftypes.List{ElementType: setWOObjType}, setWO)
		}
		if rev != nil {
			rawAttrs["set_wo_revision"] = tftypes.NewValue(tftypes.Number, rev)
		}
		return tfsdk.Config{
			Schema: schemaResp.Schema,
			Raw:    tftypes.NewValue(schemaResp.Schema.Type().TerraformType(ctx), rawAttrs),
		}
	}

	t.Run("non-empty set_wo without set_wo_revision fails", func(t *testing.T) {
		resp := &resource.ValidateConfigResponse{}
		cfg := buildConfig([]tftypes.Value{
			tftypes.NewValue(setWOObjType, map[string]tftypes.Value{
				"name":  tftypes.NewValue(tftypes.String, "secrets.DB_PASSWORD"),
				"value": tftypes.NewValue(tftypes.String, "dummy"),
				"type":  tftypes.NewValue(tftypes.String, nil),
			}),
		}, nil)
		r.ValidateConfig(ctx, resource.ValidateConfigRequest{Config: cfg}, resp)
		assert.True(t, resp.Diagnostics.HasError())
	})

	t.Run("non-empty set_wo with set_wo_revision passes", func(t *testing.T) {
		resp := &resource.ValidateConfigResponse{}
		cfg := buildConfig([]tftypes.Value{
			tftypes.NewValue(setWOObjType, map[string]tftypes.Value{
				"name":  tftypes.NewValue(tftypes.String, "secrets.DB_PASSWORD"),
				"value": tftypes.NewValue(tftypes.String, "dummy"),
				"type":  tftypes.NewValue(tftypes.String, nil),
			}),
		}, 1)
		r.ValidateConfig(ctx, resource.ValidateConfigRequest{Config: cfg}, resp)
		assert.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	})
}

func TestRecomputeMetadata_DetectsSetWORevisionChange(t *testing.T) {
	base := HelmReleaseModel{
		Chart:         types.StringValue("chart"),
		Repository:    types.StringNull(),
		Version:       types.StringValue("0.1.0"),
		Values:        types.ListNull(types.StringType),
		Set:           types.ListNull(setResourceObjectType),
		SetSensitive:  types.ListNull(setResourceObjectType),
		SetList:       types.ListNull(types.ObjectType{AttrTypes: map[string]attr.Type{"name": types.StringType, "value": types.ListType{ElemType: types.StringType}}}),
		SetWORevision: types.Int64Value(1),
	}
	next := base
	assert.False(t, recomputeMetadata(next, &base))
	next.SetWORevision = types.Int64Value(2)
	assert.True(t, recomputeMetadata(next, &base))
}

func TestApplyWriteOnlyValues_RedactsParseErrors(t *testing.T) {
	base := map[string]interface{}{}
	woConfig := &HelmReleaseModel{
		SetWO: setSensitiveList(t,
			sensitiveEntry("secrets.DB_PASSWORD", "super-secret-wo,unterminated"),
		),
	}
	diags := applyWriteOnlyValues(context.Background(), woConfig, base)
	require.True(t, diags.HasError())
	for _, d := range diags {
		assert.NotContains(t, d.Detail(), "super-secret-wo")
	}
}
