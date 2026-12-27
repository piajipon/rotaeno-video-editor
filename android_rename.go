//go:build android

package main

// Android 的保存对话框返回的是 content:// URI，用户输入的文件名不带 .mp4 时，
// 只能在选完之后通过 DocumentsContract.renameDocument 补上后缀。
// 这里通过 Fyne 公开的 RunNative 拿到 JNIEnv / Activity（Context）来调用系统 API。

/*
#cgo LDFLAGS: -landroid -llog
#include <jni.h>
#include <stdint.h>
#include <stdlib.h>
#include <string.h>

static char *r_rename_content_uri(uintptr_t jni_env, uintptr_t ctx, const char *uri_cstr, const char *new_name) {
    JNIEnv *env = (JNIEnv *)jni_env;
    if (!env || !ctx) return NULL;

    jclass activity_class = (*env)->GetObjectClass(env, (jobject)ctx);
    if (!activity_class) { (*env)->ExceptionClear(env); return NULL; }
    jmethodID get_resolver = (*env)->GetMethodID(env, activity_class, "getContentResolver", "()Landroid/content/ContentResolver;");
    if (!get_resolver) { (*env)->ExceptionClear(env); return NULL; }
    jobject resolver = (*env)->CallObjectMethod(env, (jobject)ctx, get_resolver);
    if ((*env)->ExceptionCheck(env)) { (*env)->ExceptionClear(env); return NULL; }
    if (!resolver) return NULL;

    jclass uri_class = (*env)->FindClass(env, "android/net/Uri");
    if (!uri_class) { (*env)->ExceptionClear(env); return NULL; }
    jmethodID parse = (*env)->GetStaticMethodID(env, uri_class, "parse", "(Ljava/lang/String;)Landroid/net/Uri;");
    if (!parse) { (*env)->ExceptionClear(env); return NULL; }
    jstring juri = (*env)->NewStringUTF(env, uri_cstr);
    jobject uri = (*env)->CallStaticObjectMethod(env, uri_class, parse, juri);
    if ((*env)->ExceptionCheck(env)) { (*env)->ExceptionClear(env); return NULL; }
    if (!uri) return NULL;

    jclass doc_class = (*env)->FindClass(env, "android/provider/DocumentsContract");
    if (!doc_class) { (*env)->ExceptionClear(env); return NULL; }
    jmethodID rename = (*env)->GetStaticMethodID(env, doc_class, "renameDocument",
        "(Landroid/content/ContentResolver;Landroid/net/Uri;Ljava/lang/String;)Landroid/net/Uri;");
    if (!rename) { (*env)->ExceptionClear(env); return NULL; }
    jstring jname = (*env)->NewStringUTF(env, new_name);
    jobject new_uri = (*env)->CallStaticObjectMethod(env, doc_class, rename, resolver, uri, jname);
    if ((*env)->ExceptionCheck(env)) { (*env)->ExceptionClear(env); return NULL; }
    if (!new_uri) return NULL;

    jmethodID to_string = (*env)->GetMethodID(env, uri_class, "toString", "()Ljava/lang/String;");
    if (!to_string) { (*env)->ExceptionClear(env); return NULL; }
    jstring result = (*env)->CallObjectMethod(env, new_uri, to_string);
    if ((*env)->ExceptionCheck(env)) { (*env)->ExceptionClear(env); return NULL; }
    if (!result) return NULL;
    const char *chars = (*env)->GetStringUTFChars(env, result, NULL);
    if (!chars) return NULL;
    size_t len = strlen(chars);
    char *out = malloc(len + 1);
    if (out) memcpy(out, chars, len + 1);
    (*env)->ReleaseStringUTFChars(env, result, chars);
    return out;
}

// 查询 content:// 文档当前的显示名。文件管理器可能在保存对话框里把名字改掉，
// 也可能把我们在程序里填的名字直接采用；用这个判断到底要不要重命名。
static char *r_content_display_name(uintptr_t jni_env, uintptr_t ctx, const char *uri_cstr) {
    JNIEnv *env = (JNIEnv *)jni_env;
    if (!env || !ctx) return NULL;

    jclass activity_class = (*env)->GetObjectClass(env, (jobject)ctx);
    if (!activity_class) { (*env)->ExceptionClear(env); return NULL; }
    jmethodID get_resolver = (*env)->GetMethodID(env, activity_class, "getContentResolver", "()Landroid/content/ContentResolver;");
    if (!get_resolver) { (*env)->ExceptionClear(env); return NULL; }
    jobject resolver = (*env)->CallObjectMethod(env, (jobject)ctx, get_resolver);
    if ((*env)->ExceptionCheck(env)) { (*env)->ExceptionClear(env); return NULL; }
    if (!resolver) return NULL;

    jclass uri_class = (*env)->FindClass(env, "android/net/Uri");
    if (!uri_class) { (*env)->ExceptionClear(env); return NULL; }
    jmethodID parse = (*env)->GetStaticMethodID(env, uri_class, "parse", "(Ljava/lang/String;)Landroid/net/Uri;");
    if (!parse) { (*env)->ExceptionClear(env); return NULL; }
    jstring juri = (*env)->NewStringUTF(env, uri_cstr);
    jobject uri = (*env)->CallStaticObjectMethod(env, uri_class, parse, juri);
    if ((*env)->ExceptionCheck(env)) { (*env)->ExceptionClear(env); return NULL; }
    if (!uri) return NULL;

    jclass string_class = (*env)->FindClass(env, "java/lang/String");
    if (!string_class) { (*env)->ExceptionClear(env); return NULL; }
    jstring col = (*env)->NewStringUTF(env, "_display_name");
    jobjectArray project = (*env)->NewObjectArray(env, 1, string_class, col);
    if ((*env)->ExceptionCheck(env)) { (*env)->ExceptionClear(env); return NULL; }

    jclass resolver_class = (*env)->GetObjectClass(env, resolver);
    jmethodID query = (*env)->GetMethodID(env, resolver_class, "query",
        "(Landroid/net/Uri;[Ljava/lang/String;Ljava/lang/String;[Ljava/lang/String;Ljava/lang/String;)Landroid/database/Cursor;");
    if (!query) { (*env)->ExceptionClear(env); return NULL; }
    jobject cursor = (*env)->CallObjectMethod(env, resolver, query, uri, project, NULL, NULL, NULL);
    if ((*env)->ExceptionCheck(env)) { (*env)->ExceptionClear(env); return NULL; }
    if (!cursor) return NULL;

    jclass cursor_class = (*env)->GetObjectClass(env, cursor);
    jmethodID move = (*env)->GetMethodID(env, cursor_class, "moveToFirst", "()Z");
    jmethodID get = (*env)->GetMethodID(env, cursor_class, "getString", "(I)Ljava/lang/String;");
    jmethodID close = (*env)->GetMethodID(env, cursor_class, "close", "()V");
    char *out = NULL;
    if (move && get && !(*env)->ExceptionCheck(env) &&
        (*env)->CallBooleanMethod(env, cursor, move) == JNI_TRUE) {
        jstring name = (jstring)(*env)->CallObjectMethod(env, cursor, get, 0);
        if (name && !(*env)->ExceptionCheck(env)) {
            const char *chars = (*env)->GetStringUTFChars(env, name, NULL);
            if (chars) {
                size_t len = strlen(chars);
                out = malloc(len + 1);
                if (out) memcpy(out, chars, len + 1);
                (*env)->ReleaseStringUTFChars(env, name, chars);
            }
        }
    }
    if ((*env)->ExceptionCheck(env)) (*env)->ExceptionClear(env);
    if (close) (*env)->CallVoidMethod(env, cursor, close);
    return out;
}
*/
import "C"

import (
	"errors"
	"unsafe"

	"fyne.io/fyne/v2"
	fynedriver "fyne.io/fyne/v2/driver"
)

// renameContentURI 用 DocumentsContract.renameDocument 把 content:// 文档改名为 newName，
// 返回重命名后的 URI。提供方不支持重命名时返回错误，由调用方决定是否退回原名。
func renameContentURI(win fyne.Window, uri, newName string) (string, error) {
	native, ok := win.(fynedriver.NativeWindow)
	if !ok {
		return "", errors.New("当前窗口不支持原生调用")
	}
	var result string
	var callErr error
	native.RunNative(func(context any) {
		ac, ok := context.(*fynedriver.AndroidWindowContext)
		if !ok || ac == nil {
			callErr = errors.New("Android 上下文不可用")
			return
		}
		curi := C.CString(uri)
		cname := C.CString(newName)
		defer C.free(unsafe.Pointer(curi))
		defer C.free(unsafe.Pointer(cname))
		res := C.r_rename_content_uri(C.uintptr_t(ac.Env), C.uintptr_t(ac.Ctx), curi, cname)
		if res == nil {
			callErr = errors.New("文件提供方不支持重命名")
			return
		}
		result = C.GoString(res)
		C.free(unsafe.Pointer(res))
	})
	if callErr != nil {
		return "", callErr
	}
	return result, nil
}

// contentDisplayName 查询 content:// 文档现在的显示名；查不到时返回错误，由调用方决定如何退回。
func contentDisplayName(win fyne.Window, uri string) (string, error) {
	native, ok := win.(fynedriver.NativeWindow)
	if !ok {
		return "", errors.New("当前窗口不支持原生调用")
	}
	var result string
	var callErr error
	native.RunNative(func(context any) {
		ac, ok := context.(*fynedriver.AndroidWindowContext)
		if !ok || ac == nil {
			callErr = errors.New("Android 上下文不可用")
			return
		}
		curi := C.CString(uri)
		defer C.free(unsafe.Pointer(curi))
		res := C.r_content_display_name(C.uintptr_t(ac.Env), C.uintptr_t(ac.Ctx), curi)
		if res == nil {
			callErr = errors.New("查询文件名失败")
			return
		}
		result = C.GoString(res)
		C.free(unsafe.Pointer(res))
	})
	if callErr != nil {
		return "", callErr
	}
	return result, nil
}
