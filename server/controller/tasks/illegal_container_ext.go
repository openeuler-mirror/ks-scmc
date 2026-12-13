/*
 * 不是通过安全容器客户端创建的容器也是非法的
 * 见: 116507
// */

package tasks

import (
	"context"
	"fmt"
	"strings"
