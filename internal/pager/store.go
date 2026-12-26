package pager

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
)

// rowStore 保存查看器已经读取并格式化过的行。行数较小时全部放在内存中，
// 超过内存上限后把行数据和偏移索引写入临时文件，内存只在读取时解码单行。
// 所有方法都可以被加载协程和界面协程并发调用。
type rowStore struct {
	mu       sync.Mutex
	memLimit int
	count    int
	rows     [][]string

	spilled    bool
	tempDir    string
	dataFile   *os.File
	indexFile  *os.File
	dataOffset int64
}

// newRowStore 创建行存储，memoryLimit 为最多在内存中保留的行数。
func newRowStore(memoryLimit int) *rowStore {
	if memoryLimit <= 0 {
		memoryLimit = 1000
	}
	return &rowStore{memLimit: memoryLimit}
}

// Len 返回已保存的行数。
func (s *rowStore) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.count
}

// Append 追加一行。调用方传入的切片会被复制，后续修改不会影响存储内容。
func (s *rowStore) Append(cells []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if !s.spilled && s.count < s.memLimit {
		s.rows = append(s.rows, copyCells(cells))
		s.count++
		return nil
	}
	if !s.spilled {
		if err := s.spillLocked(); err != nil {
			return err
		}
	}
	return s.appendDiskLocked(cells)
}

// Get 返回第 index 行的副本，越界时返回 nil。
func (s *rowStore) Get(index int) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if index < 0 || index >= s.count {
		return nil
	}
	if !s.spilled {
		return copyCells(s.rows[index])
	}
	cells, err := s.readDiskLocked(index)
	if err != nil {
		return nil
	}
	return cells
}

// Close 关闭并删除临时文件。多次调用是安全的。
func (s *rowStore) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dataFile != nil {
		_ = s.dataFile.Close()
		s.dataFile = nil
	}
	if s.indexFile != nil {
		_ = s.indexFile.Close()
		s.indexFile = nil
	}
	if s.spilled {
		_ = os.RemoveAll(s.tempDir)
		s.spilled = false
		s.tempDir = ""
	}
	s.rows = nil
	s.count = 0
}

func copyCells(cells []string) []string {
	copied := make([]string, len(cells))
	copy(copied, cells)
	return copied
}

// spillLocked 把当前内存中的行写入临时文件并初始化索引。
func (s *rowStore) spillLocked() error {
	dir, err := os.MkdirTemp("", "sql-x-pager-*")
	if err != nil {
		return fmt.Errorf("创建分页临时目录失败：%w", err)
	}
	dataFile, err := os.CreateTemp(dir, "rows-*.data")
	if err != nil {
		_ = os.RemoveAll(dir)
		return fmt.Errorf("创建分页临时文件失败：%w", err)
	}
	indexFile, err := os.CreateTemp(dir, "index-*.idx")
	if err != nil {
		_ = dataFile.Close()
		_ = os.RemoveAll(dir)
		return fmt.Errorf("创建分页索引文件失败：%w", err)
	}
	s.tempDir = dir
	s.dataFile = dataFile
	s.indexFile = indexFile
	s.spilled = true

	rows := s.rows
	s.rows = nil
	s.count = 0
	for _, row := range rows {
		if err := s.appendDiskLocked(row); err != nil {
			return err
		}
	}
	return nil
}

// appendDiskLocked 把一行编码后追加到数据文件，并把偏移写入索引文件。
// 记录格式为 8 字节小端负载长度加负载，索引项为 8 字节小端数据偏移。
func (s *rowStore) appendDiskLocked(cells []string) error {
	payload := encodeCells(cells)
	if len(payload) > int(^uint64(0)>>1) {
		return errors.New("分页行数据过大")
	}
	offset := s.dataOffset
	var header [8]byte
	binary.LittleEndian.PutUint64(header[:], uint64(len(payload)))
	if _, err := s.dataFile.WriteAt(header[:], offset); err != nil {
		return fmt.Errorf("写入分页临时数据失败：%w", err)
	}
	if _, err := s.dataFile.WriteAt(payload, offset+8); err != nil {
		return fmt.Errorf("写入分页临时数据失败：%w", err)
	}
	var index [8]byte
	binary.LittleEndian.PutUint64(index[:], uint64(offset))
	if _, err := s.indexFile.WriteAt(index[:], int64(s.count)*8); err != nil {
		return fmt.Errorf("写入分页索引失败：%w", err)
	}
	s.dataOffset = offset + 8 + int64(len(payload))
	s.count++
	return nil
}

func (s *rowStore) readDiskLocked(index int) ([]string, error) {
	var rawOffset [8]byte
	if _, err := s.indexFile.ReadAt(rawOffset[:], int64(index)*8); err != nil {
		return nil, err
	}
	offset := int64(binary.LittleEndian.Uint64(rawOffset[:]))
	var rawLength [8]byte
	if _, err := s.dataFile.ReadAt(rawLength[:], offset); err != nil {
		return nil, err
	}
	length := binary.LittleEndian.Uint64(rawLength[:])
	if length > 1<<31 {
		return nil, errors.New("分页临时数据格式无效")
	}
	payload := make([]byte, int(length))
	if _, err := s.dataFile.ReadAt(payload, offset+8); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	return decodeCells(payload)
}

// encodeCells 使用 varint 编码单元格数量和每个字符串的长度与内容。
func encodeCells(cells []string) []byte {
	size := binary.MaxVarintLen64 * (len(cells) + 1)
	for _, cell := range cells {
		size += len(cell)
	}
	buffer := make([]byte, 0, size)
	buffer = binary.AppendUvarint(buffer, uint64(len(cells)))
	for _, cell := range cells {
		buffer = binary.AppendUvarint(buffer, uint64(len(cell)))
		buffer = append(buffer, cell...)
	}
	return buffer
}

func decodeCells(payload []byte) ([]string, error) {
	count, used := binary.Uvarint(payload)
	if used <= 0 || count > 1<<20 {
		return nil, errors.New("分页临时数据格式无效")
	}
	payload = payload[used:]
	cells := make([]string, 0, int(count))
	for i := uint64(0); i < count; i++ {
		length, used := binary.Uvarint(payload)
		if used <= 0 || length > uint64(len(payload)-used) {
			return nil, errors.New("分页临时数据格式无效")
		}
		payload = payload[used:]
		cells = append(cells, string(payload[:length]))
		payload = payload[length:]
	}
	if len(payload) != 0 {
		return nil, errors.New("分页临时数据格式无效")
	}
	return cells, nil
}
