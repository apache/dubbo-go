/*
 * Licensed to the Apache Software Foundation (ASF) under one or more
 * contributor license agreements.  See the NOTICE file distributed with
 * this work for additional information regarding copyright ownership.
 * The ASF licenses this file to You under the Apache License, Version 2.0
 * (the "License"); you may not use this file except in compliance with
 * the License.  You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package file

import (
	"fmt"
	"os"
	"testing"
	"time"
)

import (
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common"
	"dubbo.apache.org/dubbo-go/v3/common/extension"
	"dubbo.apache.org/dubbo-go/v3/config_center"
)

const (
	key = "com_dubbo_go"
)

func initFileData(t *testing.T) (*FileSystemDynamicConfiguration, error) {
	urlString := "registry://127.0.0.1:2181"
	// Without an explicit directory the config center lives in ~/.dubbo/config-center,
	// which destroy would then delete.
	regurl, err := common.NewURL(urlString, common.WithParamsValue(ConfigCenterDirParamName, t.TempDir()))
	require.NoError(t, err)
	factory, err := extension.GetConfigCenterFactory("file")
	require.NoError(t, err)
	dc, err := factory.GetDynamicConfiguration(regurl)
	require.NoError(t, err)

	return dc.(*FileSystemDynamicConfiguration), err
}

func TestPublishAndGetConfig(t *testing.T) {
	file, err := initFileData(t)
	require.NoError(t, err)
	err = file.PublishConfig(key, "", "A")
	require.NoError(t, err)

	prop, err := file.GetProperties(key)
	require.NoError(t, err)
	assert.Equal(t, "A", prop)

	defer destroy(file.rootPath, file)
}

func TestAddListener(t *testing.T) {
	file, err := initFileData(t)
	require.NoError(t, err)
	group := "dubbogo"
	value := "Test Value"
	err = file.PublishConfig(key, group, value)
	require.NoError(t, err)

	listener := &mockDataListener{}
	file.AddListener(key, listener, config_center.WithGroup(group))

	value = "Test Value 2"
	err = file.PublishConfig(key, group, value)
	require.NoError(t, err)
	// remove need wait a moment
	time.Sleep(time.Second)
	defer destroy(file.rootPath, file)
}

func TestRemoveListener(t *testing.T) {
	file, err := initFileData(t)
	require.NoError(t, err)
	group := "dubbogo"
	value := "Test Value"
	err = file.PublishConfig(key, group, value)
	require.NoError(t, err)

	listener := &mockDataListener{}
	file.AddListener(key, listener, config_center.WithGroup(group))

	value = "Test Value 2"
	err = file.PublishConfig(key, group, value)
	require.NoError(t, err)

	// make sure callback before RemoveListener
	time.Sleep(time.Second)
	file.RemoveListener(key, listener, config_center.WithGroup(group))
	value = "Test Value 3"
	err = file.PublishConfig(key, group, value)
	require.NoError(t, err)
	// remove need wait a moment
	time.Sleep(time.Second)
	defer destroy(file.rootPath, file)
}

func TestGetConfigKeysByGroup(t *testing.T) {
	file, err := initFileData(t)
	require.NoError(t, err)
	group := "dubbogo"
	value := "Test Value"
	err = file.PublishConfig(key, group, value)
	require.NoError(t, err)
	gs, err := file.GetConfigKeysByGroup(group)
	require.NoError(t, err)
	assert.Equal(t, 1, gs.Size())
	assert.Equal(t, key, gs.Values()[0])
	// remove need wait a moment
	time.Sleep(time.Second)
	defer destroy(file.rootPath, file)
}

func TestGetConfig(t *testing.T) {
	file, err := initFileData(t)
	require.NoError(t, err)
	group := "dubbogo"
	value := "Test Value"
	err = file.PublishConfig(key, group, value)
	require.NoError(t, err)
	prop, err := file.GetProperties(key, config_center.WithGroup(group))
	require.NoError(t, err)
	assert.Equal(t, value, prop)
	defer destroy(file.rootPath, file)
}

func TestPublishConfig(t *testing.T) {
	file, err := initFileData(t)
	require.NoError(t, err)
	group := "dubbogo"
	value := "Test Value"
	err = file.PublishConfig(key, group, value)
	require.NoError(t, err)
	prop, err := file.GetInternalProperty(key, config_center.WithGroup(group))
	require.NoError(t, err)
	assert.Equal(t, value, prop)
	defer destroy(file.rootPath, file)
}

func destroy(path string, fdc *FileSystemDynamicConfiguration) {
	fdc.Close()
	os.RemoveAll(path)
}

type mockDataListener struct{}

func (l *mockDataListener) Process(configType *config_center.ConfigChangeEvent) {
	fmt.Printf("process!!!!! %v", configType)
}

func TestGetConfigKeysByGroupReadError(t *testing.T) {
	file, err := initFileData(t)
	require.NoError(t, err)
	defer destroy(file.rootPath, file)

	// a group that has nothing published yet is empty
	gs, err := file.GetConfigKeysByGroup("unpublished")
	require.NoError(t, err)
	assert.Equal(t, 0, gs.Size())

	// a group path that cannot be listed is an error
	require.NoError(t, os.WriteFile(file.GetPath("", "broken"), []byte("not a directory"), 0o600))
	gs, err = file.GetConfigKeysByGroup("broken")
	require.Error(t, err)
	assert.Nil(t, gs)
}
