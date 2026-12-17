// Copyright IBM Corp. 2017, 2026
// SPDX-License-Identifier: MPL-2.0

package helm

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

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
