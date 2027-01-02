package servicerequest

// 服务请求审批链的能力契约。
//
// MaxApprovalChainLevels 是服务请求**执行能力**的层级上限：服务请求的状态机
// 只建模到三级（manager → it → security），履约门禁、前端进度展示与
// 审批行推进都按三级写死。超过该上限的链在**员工提交**阶段才会被拒绝
// （handlers/service_request/service.go::Create），那是「管理员配置成功、
// 普通员工申请失败」的业务断点。
//
// 本常量是服务请求域的能力事实源，被两处共用：
//   - handlers/service_request：提交阶段的层级上限校验；
//   - handlers/service_catalog：目录专属审批链**绑定**阶段的可用性判定
//     （绑定即承诺「这条链能被服务请求执行」，因此超限的链在绑定时就该被
//     拒绝，而不是等员工提交）。
//
// 放在 domain/ 而不是某个 handlers/ 域里：绑定方向是
// service_request → service_catalog（单向），service_catalog 不能反向
// import service_request，共享常量必须落在两域之下、彼此之上的中立层。
//
// 注意这是**服务请求域**的能力约束，不是全局多级审批限制：change 域支持
// 任意层级数，不受此限制影响（K1.3 INV-09）。
const MaxApprovalChainLevels = 3
