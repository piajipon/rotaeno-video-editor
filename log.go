package main

import (
	"bufio"
	"fmt"
	"os"
	"runtime"
	"time"
)

const (
	timeFormat = "2006-01-02 15:04:05"
)

var (
	DEBUG = 1
	INFO  = 2
	WARN  = 3
	ERROR = 4
	FATAL = 5
)

type Log struct {
	filePath string
	level    int
}

// NewLog 创建日志对象。
// 日志文件是 UTF-8，新建文件时先写一个 BOM，这样用记事本打开中文也不会乱码。
func NewLog(filePath string, level int) *Log {
	if _, err := os.Stat(filePath); os.IsNotExist(err) {
		if file, err := os.Create(filePath); err == nil {
			file.Write([]byte{0xEF, 0xBB, 0xBF})
			file.Close()
		}
	}
	return &Log{
		filePath: filePath,
		level:    level,
	}
}

func getCallerName() string {
	var pcs [1]uintptr
	runtime.Callers(3, pcs[:])
	f := runtime.FuncForPC(pcs[0])
	if f != nil {
		return f.Name()
	}
	return "unknown"
}

func (l *Log) appendLineToFile(data string) error {
	file, err := os.OpenFile(l.filePath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		return err
	}
	defer file.Close()
	writer := bufio.NewWriter(file)
	_, err = writer.WriteString(data + "\n")
	if err != nil {
		return err
	}
	err = writer.Flush()
	return err
}

func (l *Log) GetLevel() int {
	return l.level
}

func (l *Log) SetLevel(level int) {
	l.level = level
}

// 调试日志
func (l *Log) Debug(format string, params ...interface{}) {
	if l.level > DEBUG {
		return
	}
	funcName := getCallerName()
	data := time.Now().Format(timeFormat) + " DEBUG " + funcName + ": " + fmt.Sprintf(format, params...)
	l.appendLineToFile(data)
}

// 常规日志
func (l *Log) Info(format string, params ...interface{}) {
	if l.level > INFO {
		return
	}
	funcName := getCallerName()
	data := time.Now().Format(timeFormat) + " INFO " + funcName + ": " + fmt.Sprintf(format, params...)
	l.appendLineToFile(data)
}

// 警告日志
func (l *Log) Warn(format string, params ...interface{}) {
	if l.level > WARN {
		return
	}
	funcName := getCallerName()
	data := time.Now().Format(timeFormat) + " WARN " + funcName + ": " + fmt.Sprintf(format, params...)
	l.appendLineToFile(data)
}

// 错误日志
func (l *Log) Error(format string, params ...interface{}) {
	if l.level > ERROR {
		return
	}
	funcName := getCallerName()
	data := time.Now().Format(timeFormat) + " ERROR " + funcName + ": " + fmt.Sprintf(format, params...)
	l.appendLineToFile(data)
}

// 致命错误日志，打印该日志后终止程序
func (l *Log) Fatal(format string, params ...interface{}) {
	funcName := getCallerName()
	data := time.Now().Format(timeFormat) + " FATAL " + funcName + ": " + fmt.Sprintf(format, params...)
	l.appendLineToFile(data)
	os.Exit(0)
}
