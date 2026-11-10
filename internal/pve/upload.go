// ISO 上传：把前端上传的文件流转发到 PVE 的 storage upload 接口。
package pve

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// UploadISO 转发 ISO 文件到 PVE。
//
// 注意：PVE 的 upload 接口**不支持 chunked 传输编码**（直接回 501
// "chunked transfer encoding not supported"），所以不能像以前那样用 io.Pipe
// 边读边发（ContentLength=-1 会让 Go 走 chunked）。这里改成手工拼 multipart：
// 前后两段文本的字节数已知，加上文件长度就是整包长度，可以先声明 Content-Length
// 再按 pre + 文件 + post 的顺序流式发送，内存占用与原实现相同。
func (c *Client) UploadISO(node, store, filename string, r io.Reader, size int64) (map[string]any, error) {
	if err := c.login(); err != nil {
		return nil, err
	}
	if size <= 0 {
		return nil, fmt.Errorf("无法确定文件大小（Content-Length 缺失）")
	}

	buf := make([]byte, 12)
	if _, err := rand.Read(buf); err != nil {
		return nil, err
	}
	boundary := "----PvePanel" + hex.EncodeToString(buf)

	var pre, post bytes.Buffer
	pre.WriteString("--" + boundary + "\r\n")
	pre.WriteString(`Content-Disposition: form-data; name="content"` + "\r\n\r\n")
	pre.WriteString("iso\r\n") // 普通字段必须排在文件之前，PVE 是流式顺序解析的
	pre.WriteString("--" + boundary + "\r\n")
	pre.WriteString(`Content-Disposition: form-data; name="filename"; filename="` + escapeQuotes(filename) + `"` + "\r\n")
	pre.WriteString("Content-Type: application/octet-stream\r\n\r\n")

	post.WriteString("\r\n--" + boundary + "--\r\n")

	body := io.MultiReader(&pre, io.LimitReader(r, size), &post)
	total := int64(pre.Len()) + size + int64(post.Len())

	path := fmt.Sprintf("/api2/json/nodes/%s/storage/%s/upload", node, store)
	req, err := http.NewRequest(http.MethodPost, strings.TrimSuffix(c.baseFor(path), "/")+path, body)
	if err != nil {
		return nil, err
	}
	req.ContentLength = total // 关键：声明长度，禁止 chunked
	req.Header.Set("Content-Type", "multipart/form-data; boundary="+boundary)
	c.setAuth(req)

	resp, err := c.httpBig.Do(req)
	if err != nil {
		return nil, fmt.Errorf("上传到 PVE: %w", err)
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 400 {
		return nil, &APIError{Status: resp.StatusCode, Body: string(respBody)}
	}
	var out map[string]any
	if err := json.Unmarshal(respBody, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func escapeQuotes(s string) string {
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s)
}

// DeleteISO 删除存储中的 ISO。
func (c *Client) DeleteISO(node, store, volid string) error {
	_, err := c.del(fmt.Sprintf("/api2/json/nodes/%s/storage/%s/content/%s", node, store, url.PathEscape(volid)))
	return err
}
