// 存储/磁盘相关操作：ISO 上传删除、备份列表、物理磁盘。
package api

import (
	"net/http"
	"regexp"
	"strconv"

	"pvekube/internal/pve"
)

var isoNameRe = regexp.MustCompile(`(?i)^[\w\-. ]+\.(iso|img)$`)

// handleISOUpload 分片流式转发 ISO 上传。
func (s *Server) handleISOUpload(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseMultipartForm(32 << 20); err != nil { // 表单头 32MB，文件体流式
		writeErr(w, 400, "上传请求格式错误")
		return
	}
	store := r.FormValue("storage")
	if store == "" {
		store = "local"
	}
	file, header, err := r.FormFile("filename")
	if err != nil {
		writeErr(w, 400, "缺少上传文件")
		return
	}
	defer file.Close()
	if !isoNameRe.MatchString(header.Filename) {
		writeErr(w, 400, "仅支持 .iso / .img 文件")
		return
	}

	node, err := s.curNode(r)
	if err != nil {
		s.fail(w, r, "上传镜像", header.Filename, err)
		return
	}

	out, err := s.pve.UploadISO(node, store, header.Filename, file, header.Size)
	if err != nil {
		s.fail(w, r, "上传镜像", header.Filename, err)
		return
	}
	s.recordAudit(w, r, "上传镜像", header.Filename+" → "+store, "")
	writeOK(w, out)
}

func (s *Server) handleISODelete(w http.ResponseWriter, r *http.Request) {
	volid := r.URL.Query().Get("volid")
	if volid == "" {
		writeErr(w, 400, "缺少 volid")
		return
	}
	node, err := s.curNode(r)
	if err != nil {
		s.fail(w, r, "删除镜像", volid, err)
		return
	}
	// 从 volid (store:iso/xxx) 解析存储名
	store := "local"
	for i := 0; i < len(volid); i++ {
		if volid[i] == ':' {
			store = volid[:i]
			break
		}
	}
	if err := s.pve.DeleteISO(node, store, volid); err != nil {
		s.fail(w, r, "删除镜像", volid, err)
		return
	}
	s.recordAudit(w, r, "删除镜像", volid, "")
	writeOK(w, nil)
}

// handleBackups 备份列表：?store=nfs-bak&vmid=104；不传 store 则遍历所有支持 backup 的存储。
func (s *Server) handleBackups(w http.ResponseWriter, r *http.Request) {
	// 备份文件存在节点本地存储上：指定了 vmid 就按该 VM 所在的节点查，否则用当前节点
	vmid, _ := strconv.Atoi(r.URL.Query().Get("vmid"))
	node := ""
	if vmid > 0 {
		if vm, err := s.findVM(vmid); err == nil {
			node = vm.Node
		}
	}
	var err error
	if node == "" {
		node, err = s.curNode(r)
		if err != nil {
			s.fail(w, r, "查询备份", "", err)
			return
		}
	}

	store := r.URL.Query().Get("store")
	var stores []string
	if store != "" {
		// 存储名要拼进 PVE 的 API 路径，先校验，避免路径注入
		if err := sanitizeName(store, "存储名"); err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		stores = []string{store}
	} else {
		stores, err = s.pve.GetStoresByContent(node, "backup")
		if err != nil {
			s.fail(w, r, "查询备份", node, err)
			return
		}
	}
	type backupItem struct {
		pve.ContentItem
		Storage string `json:"storage"`
	}
	var out []backupItem
	for _, st := range stores {
		items, err := s.pve.ListBackups(node, st, vmid)
		if err != nil {
			continue
		}
		for _, it := range items {
			out = append(out, backupItem{ContentItem: it, Storage: st})
		}
	}
	writeOK(w, out)
}

// handleNodeDisks 物理磁盘列表。
func (s *Server) handleNodeDisks(w http.ResponseWriter, r *http.Request) {
	node := r.PathValue("node")
	if !validNode(node) {
		writeErr(w, 400, "节点名不合法")
		return
	}
	if v := nodeResGet(diskCache, node); v != nil {
		writeOK(w, v)
		return
	}
	disks, err := s.pve.GetPhysicalDisks(node)
	if err != nil {
		s.fail(w, r, "查询物理磁盘", node, err)
		return
	}
	nodeResPut(diskCache, node, disks)
	writeOK(w, disks)
}
